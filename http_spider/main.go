package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/proxy"
)

const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"

var sourceURLPattern = regexp.MustCompile(`(?is)<source\b[^>]*\bsrc\s*=\s*["']([^"']+)["']`)
var encodedSourcePattern = regexp.MustCompile(`(?is)strencode2\(\s*["']([^"']+)["']\s*\)`)

type video struct {
	ViewURL string
	ViewKey string
	Title   string
}

type downloadResult struct {
	Video      video
	Path       string
	Bytes      int64
	Skipped    bool
	SkipReason string
	Err        error
}

func main() {
	pageURL := flag.String("u", "https://www.91porn.com/v.php?next=watch&page=1", "list or video page URL")
	downloadURL := flag.String("download-url", "", "media URL to download directly, without fetching a page")
	refererURL := flag.String("referer", "", "optional Referer header for -download-url")
	outputName := flag.String("name", "", "optional output filename for -download-url")
	outputDir := flag.String("o", "./downloads", "directory for downloaded videos")
	databasePath := flag.String("db", "./.spider91-http.db", "SQLite database for completed-download deduplication")
	disableDatabase := flag.Bool("no-db", false, "disable SQLite completed-download deduplication")
	proxyURL := flag.String("p", "", "optional HTTP or SOCKS5 proxy URL")
	parallel := flag.Int("t", 2, "number of simultaneous downloads")
	limit := flag.Int("limit", 5, "maximum videos to process from a list page")
	dryRun := flag.Bool("dry-run", false, "discover video URLs without downloading media")
	flag.Parse()

	if *parallel < 1 {
		fmt.Fprintln(os.Stderr, "-t must be at least 1")
		os.Exit(2)
	}
	if *limit < 1 {
		fmt.Fprintln(os.Stderr, "-limit must be at least 1")
		os.Exit(2)
	}

	client, err := newHTTPClient(*proxyURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "create HTTP client:", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var store *downloadStore
	if !*dryRun && !*disableDatabase {
		store, err = openDownloadStore(*databasePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open download database:", err)
			os.Exit(1)
		}
		defer store.Close()
	}
	if *downloadURL != "" {
		if *dryRun {
			fmt.Fprintln(os.Stderr, "-dry-run cannot be used with -download-url")
			os.Exit(2)
		}
		if err := os.MkdirAll(*outputDir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "create output directory:", err)
			os.Exit(1)
		}
		result, err := downloadDirect(ctx, client, store, *downloadURL, *refererURL, *outputDir, *outputName)
		if err != nil {
			fmt.Fprintln(os.Stderr, "direct download:", err)
			os.Exit(1)
		}
		printDownloadResult(result)
		return
	}

	videos, err := discoverVideos(ctx, client, *pageURL, *limit)
	if err != nil {
		fmt.Fprintln(os.Stderr, "discover videos:", err)
		os.Exit(1)
	}
	if len(videos) == 0 {
		fmt.Fprintln(os.Stderr, "no videos found")
		os.Exit(1)
	}

	if !*dryRun {
		if err := os.MkdirAll(*outputDir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, "create output directory:", err)
			os.Exit(1)
		}
	}

	results := downloadAll(ctx, client, store, videos, *outputDir, *parallel, *dryRun)
	failures := 0
	for _, result := range results {
		if result.Err != nil {
			failures++
			fmt.Fprintf(os.Stderr, "failed %s: %v\n", result.Video.ViewKey, result.Err)
			continue
		}
		if *dryRun {
			fmt.Printf("found %s (%s)\n", result.Video.Title, result.Video.ViewKey)
			continue
		}
		printDownloadResult(result)
	}
	if failures > 0 {
		os.Exit(1)
	}
}

func printDownloadResult(result downloadResult) {
	if result.Skipped {
		fmt.Printf("skipped %s (%s, %d bytes)\n", result.Path, result.SkipReason, result.Bytes)
		return
	}
	fmt.Printf("saved %s (%d bytes)\n", result.Path, result.Bytes)
}

func newHTTPClient(proxyAddress string) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          20,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   20 * time.Second,
		ExpectContinueTimeout: time.Second,
	}

	if proxyAddress != "" {
		proxyURL, err := url.Parse(proxyAddress)
		if err != nil {
			return nil, fmt.Errorf("parse proxy URL: %w", err)
		}
		switch proxyURL.Scheme {
		case "http", "https":
			transport.Proxy = http.ProxyURL(proxyURL)
		case "socks5", "socks5h":
			dialer, err := proxy.FromURL(proxyURL, proxy.Direct)
			if err != nil {
				return nil, fmt.Errorf("configure SOCKS5 proxy: %w", err)
			}
			contextDialer, ok := dialer.(proxy.ContextDialer)
			if !ok {
				return nil, errors.New("SOCKS5 proxy does not support context-aware dialing")
			}
			transport.Proxy = nil
			transport.DialContext = contextDialer.DialContext
		default:
			return nil, fmt.Errorf("unsupported proxy scheme %q", proxyURL.Scheme)
		}
	}

	return &http.Client{Jar: jar, Transport: transport}, nil
}

func discoverVideos(ctx context.Context, client *http.Client, rawURL string, limit int) ([]video, error) {
	pageURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse page URL: %w", err)
	}
	if pageURL.Query().Get("viewkey") != "" {
		return []video{{ViewURL: pageURL.String(), ViewKey: pageURL.Query().Get("viewkey")}}, nil
	}

	body, err := fetchPage(ctx, client, pageURL.String(), "")
	if err != nil {
		return nil, err
	}
	videos, err := parseListPage(pageURL, body)
	if err != nil {
		return nil, err
	}
	if len(videos) > limit {
		videos = videos[:limit]
	}
	return videos, nil
}

func parseListPage(baseURL *url.URL, body []byte) ([]video, error) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{})
	var videos []video
	document.Find("a[href*='view_video.php?viewkey=']").Each(func(_ int, selection *goquery.Selection) {
		href, exists := selection.Attr("href")
		if !exists {
			return
		}
		videoURL, err := baseURL.Parse(href)
		if err != nil {
			return
		}
		viewKey := videoURL.Query().Get("viewkey")
		if viewKey == "" {
			return
		}
		if _, exists := seen[viewKey]; exists {
			return
		}
		seen[viewKey] = struct{}{}

		title := cleanText(selection.Find(".video-title").First().Text())
		if title == "" {
			title = cleanText(selection.Text())
		}
		videos = append(videos, video{ViewURL: videoURL.String(), ViewKey: viewKey, Title: title})
	})
	return videos, nil
}

func downloadAll(ctx context.Context, client *http.Client, store *downloadStore, videos []video, outputDir string, parallel int, dryRun bool) []downloadResult {
	jobs := make(chan video)
	results := make(chan downloadResult, len(videos))
	var workers sync.WaitGroup

	for worker := 0; worker < parallel; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for item := range jobs {
				results <- downloadVideo(ctx, client, store, item, outputDir, dryRun)
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, item := range videos {
			select {
			case <-ctx.Done():
				return
			case jobs <- item:
			}
		}
	}()

	go func() {
		workers.Wait()
		close(results)
	}()

	var collected []downloadResult
	for result := range results {
		collected = append(collected, result)
	}
	return collected
}

func downloadVideo(ctx context.Context, client *http.Client, store *downloadStore, item video, outputDir string, dryRun bool) downloadResult {
	dedupKey := videoDedupKey(item.ViewKey)
	if stored, found, err := store.Find(dedupKey); err != nil {
		return downloadResult{Video: item, Err: fmt.Errorf("look up download database: %w", err)}
	} else if found {
		return downloadResult{Video: item, Path: stored.Path, Bytes: stored.Bytes, Skipped: true, SkipReason: "recorded in database"}
	}

	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		body, err := fetchPage(ctx, client, item.ViewURL, "")
		if err != nil {
			lastErr = fmt.Errorf("fetch video page: %w", err)
		} else {
			mediaURL, title, err := parseVideoPage(item.ViewURL, body)
			if err != nil {
				lastErr = err
			} else {
				if title != "" {
					item.Title = title
				}
				if dryRun {
					return downloadResult{Video: item}
				}

				fileName := safeFileName(item.Title, item.ViewKey, mediaURL)
				outputPath := filepath.Join(outputDir, fileName)
				if size, exists, err := completedFileSize(outputPath); err != nil {
					lastErr = err
				} else if exists {
					if err := store.Record(dedupKey, item.ViewURL, outputPath, size); err != nil {
						lastErr = fmt.Errorf("record existing file in download database: %w", err)
					} else {
						return downloadResult{Video: item, Path: outputPath, Bytes: size, Skipped: true, SkipReason: "file already exists"}
					}
				} else {
					bytesWritten, err := downloadFile(ctx, client, mediaURL, item.ViewURL, outputPath)
					if err == nil {
						if err := store.Record(dedupKey, item.ViewURL, outputPath, bytesWritten); err != nil {
							lastErr = fmt.Errorf("record download in database: %w", err)
						} else {
							return downloadResult{Video: item, Path: outputPath, Bytes: bytesWritten}
						}
					} else {
						lastErr = err
					}
				}
			}
		}

		if ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(attempt) * time.Second)
	}
	return downloadResult{Video: item, Err: lastErr}
}

func downloadDirect(ctx context.Context, client *http.Client, store *downloadStore, mediaURL, referer, outputDir, outputName string) (downloadResult, error) {
	parsedURL, err := url.Parse(mediaURL)
	if err != nil {
		return downloadResult{}, fmt.Errorf("parse media URL: %w", err)
	}
	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" || parsedURL.Host == "" {
		return downloadResult{}, errors.New("media URL must be an absolute HTTP or HTTPS URL")
	}

	fileName := directFileName(outputName, mediaURL)
	outputPath := filepath.Join(outputDir, fileName)
	dedupKey := directDedupKey(mediaURL)
	if stored, found, err := store.Find(dedupKey); err != nil {
		return downloadResult{}, fmt.Errorf("look up download database: %w", err)
	} else if found {
		return downloadResult{Path: stored.Path, Bytes: stored.Bytes, Skipped: true, SkipReason: "recorded in database"}, nil
	}
	if size, exists, err := completedFileSize(outputPath); err != nil {
		return downloadResult{}, err
	} else if exists {
		if err := store.Record(dedupKey, mediaURL, outputPath, size); err != nil {
			return downloadResult{}, fmt.Errorf("record existing file in download database: %w", err)
		}
		return downloadResult{Path: outputPath, Bytes: size, Skipped: true, SkipReason: "file already exists"}, nil
	}
	bytesWritten, err := downloadFile(ctx, client, mediaURL, referer, outputPath)
	if err != nil {
		return downloadResult{Path: outputPath, Bytes: bytesWritten}, err
	}
	if err := store.Record(dedupKey, mediaURL, outputPath, bytesWritten); err != nil {
		return downloadResult{}, fmt.Errorf("record download in database: %w", err)
	}
	return downloadResult{Path: outputPath, Bytes: bytesWritten}, nil
}

func videoDedupKey(viewKey string) string {
	return "video:" + viewKey
}

func directDedupKey(mediaURL string) string {
	sum := sha256.Sum256([]byte(mediaURL))
	return fmt.Sprintf("direct:%x", sum)
}

func completedFileSize(filename string) (int64, bool, error) {
	info, err := os.Stat(filename)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if info.Mode().IsRegular() && info.Size() > 0 {
		return info.Size(), true, nil
	}
	return 0, false, nil
}

func parseVideoPage(pageURL string, body []byte) (string, string, error) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}

	sourceURL := extractEncodedSourceURL(body)
	if sourceURL == "" {
		document.Find("source[src]").EachWithBreak(func(_ int, selection *goquery.Selection) bool {
			sourceURL, _ = selection.Attr("src")
			return sourceURL == ""
		})
	}
	if sourceURL == "" {
		matches := sourceURLPattern.FindSubmatch(body)
		if len(matches) == 2 {
			sourceURL = html.UnescapeString(string(matches[1]))
		}
	}
	if sourceURL == "" {
		return "", "", errors.New("video source was not found in the page HTML")
	}
	baseURL, err := url.Parse(pageURL)
	if err != nil {
		return "", "", err
	}
	resolvedURL, err := baseURL.Parse(strings.TrimSpace(sourceURL))
	if err != nil {
		return "", "", err
	}

	title := cleanText(document.Find("#videodetails h4").First().Text())
	if title == "" {
		title = cleanText(document.Find("meta[property='og:title']").First().AttrOr("content", ""))
	}
	if title == "" {
		title = cleanText(document.Find("title").First().Text())
	}
	return resolvedURL.String(), title, nil
}

func extractEncodedSourceURL(body []byte) string {
	matches := encodedSourcePattern.FindSubmatch(body)
	if len(matches) != 2 {
		return ""
	}

	decoded, err := url.PathUnescape(string(matches[1]))
	if err != nil {
		return ""
	}
	decoded = html.UnescapeString(decoded)
	sourceMatches := sourceURLPattern.FindStringSubmatch(decoded)
	if len(sourceMatches) != 2 {
		return ""
	}
	return html.UnescapeString(sourceMatches[1])
}

func fetchPage(ctx context.Context, client *http.Client, pageURL, referer string) ([]byte, error) {
	requestCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	setRequestHeaders(request, referer)

	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("unexpected HTTP status %s", response.Status)
	}
	return io.ReadAll(io.LimitReader(response.Body, 8<<20))
}

func downloadFile(ctx context.Context, client *http.Client, mediaURL, referer, outputPath string) (int64, error) {
	downloadCtx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return 0, err
	}
	setRequestHeaders(request, referer)
	request.Header.Set("Accept", "*/*")

	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return 0, fmt.Errorf("unexpected HTTP status %s", response.Status)
	}

	temporaryPath := outputPath + ".part"
	file, err := os.Create(temporaryPath)
	if err != nil {
		return 0, err
	}
	bytesWritten, copyErr := io.Copy(file, response.Body)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(temporaryPath)
		return bytesWritten, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(temporaryPath)
		return bytesWritten, closeErr
	}
	if err := os.Rename(temporaryPath, outputPath); err != nil {
		_ = os.Remove(temporaryPath)
		return bytesWritten, err
	}
	return bytesWritten, nil
}

func setRequestHeaders(request *http.Request, referer string) {
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	if referer != "" {
		request.Header.Set("Referer", referer)
	}
}

func cleanText(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func safeFileName(title, viewKey, mediaURL string) string {
	name := sanitizeFileStem(title, "video")
	extension := mediaExtension(mediaURL)
	return fmt.Sprintf("%s_%s%s", name, viewKey, extension)
}

func directFileName(outputName, mediaURL string) string {
	if outputName == "" {
		return safeFileName("download", "direct", mediaURL)
	}

	name := filepath.Base(outputName)
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	stem = sanitizeFileStem(stem, "download")
	extension := filepath.Ext(name)
	if extension == "" {
		extension = mediaExtension(mediaURL)
	}
	return stem + extension
}

func sanitizeFileStem(value, fallback string) string {
	name := strings.TrimSpace(value)
	if name == "" {
		name = fallback
	}
	name = strings.Map(func(character rune) rune {
		switch character {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return '_'
		default:
			return character
		}
	}, name)
	name = truncateRunes(name, 120)
	if runtime.GOOS == "windows" {
		name = strings.TrimRight(name, ". ")
	}
	return name
}

func mediaExtension(mediaURL string) string {
	extension := strings.ToLower(path.Ext(mustParseURL(mediaURL).Path))
	if extension == "" || len(extension) > 8 {
		return ".mp4"
	}
	return extension
}

func mustParseURL(rawURL string) *url.URL {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return &url.URL{}
	}
	return parsedURL
}

func truncateRunes(value string, maximum int) string {
	if utf8.RuneCountInString(value) <= maximum {
		return value
	}
	return string([]rune(value)[:maximum])
}
