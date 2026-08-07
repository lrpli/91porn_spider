package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestParseListPage(t *testing.T) {
	baseURL, err := url.Parse("https://www.91porn.com/v.php?next=watch&page=1")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`<a href="/view_video.php?viewkey=first&page=1"><span class="video-title"> First title </span></a><a href="/view_video.php?viewkey=first&page=2">duplicate</a><a href="/view_video.php?viewkey=second&page=1"><span class="video-title">Second title</span></a>`)
	videos, err := parseListPage(baseURL, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(videos) != 2 {
		t.Fatalf("got %d videos, want 2", len(videos))
	}
	if videos[0].ViewKey != "first" || videos[0].Title != "First title" {
		t.Fatalf("unexpected first video: %#v", videos[0])
	}
}

func TestParseVideoPage(t *testing.T) {
	body := []byte(`<html><head><meta property="og:title" content="fallback title"></head><body><div id="videodetails"><h4>Expected title</h4></div><video><source src='https://media.example/video.mp4?token=abc' type='video/mp4'></video></body></html>`)
	mediaURL, title, err := parseVideoPage("https://www.91porn.com/view_video.php?viewkey=test", body)
	if err != nil {
		t.Fatal(err)
	}
	if mediaURL != "https://media.example/video.mp4?token=abc" {
		t.Fatalf("unexpected media URL %q", mediaURL)
	}
	if title != "Expected title" {
		t.Fatalf("unexpected title %q", title)
	}
}

func TestParseVideoPagePrefersEncodedSource(t *testing.T) {
	body := []byte(`<html><head><title>Encoded source</title></head><body><source src="https://fallback.example/fallback.mp4"><script>strencode2("%3Csource%20src%3D%22https%3A%2F%2Fpreferred.example%2Fpreferred.mp4%3Ftoken%3Da%252Bb%22%3E")</script></body></html>`)
	mediaURL, _, err := parseVideoPage("https://www.91porn.com/view_video.php?viewkey=test", body)
	if err != nil {
		t.Fatal(err)
	}
	if mediaURL != "https://preferred.example/preferred.mp4?token=a%2Bb" {
		t.Fatalf("unexpected media URL %q", mediaURL)
	}
}

func TestParseVideoPageUsesRawHTMLFallback(t *testing.T) {
	body := []byte(`<script>var brokenMarkup = '<source src="https://media.example/fallback.mp4?token=abc" type="video/mp4">';`)
	mediaURL, _, err := parseVideoPage("https://www.91porn.com/view_video.php?viewkey=test", body)
	if err != nil {
		t.Fatal(err)
	}
	if mediaURL != "https://media.example/fallback.mp4?token=abc" {
		t.Fatalf("unexpected media URL %q", mediaURL)
	}
}

func TestSafeFileName(t *testing.T) {
	fileName := safeFileName(`bad:/name?`, "viewkey", "https://media.example/movie.mp4?token=abc")
	if fileName != "bad__name__viewkey.mp4" {
		t.Fatalf("unexpected file name %q", fileName)
	}
}

func TestDirectFileName(t *testing.T) {
	fileName := directFileName("../custom:name", "https://media.example/movie.mp4?token=abc")
	if fileName != "custom_name.mp4" {
		t.Fatalf("unexpected file name %q", fileName)
	}
}

func TestDownloadVideoSavesMediaFile(t *testing.T) {
	media := []byte("test media data")
	mediaRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/video":
			response.Header().Set("Content-Type", "text/html")
			_, _ = response.Write([]byte(`<html><div id="videodetails"><h4>Saved title</h4></div><source src="/media.mp4" type="video/mp4"></html>`))
		case "/media.mp4":
			mediaRequests++
			response.Header().Set("Content-Type", "video/mp4")
			_, _ = response.Write(media)
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()

	client, err := newHTTPClient("")
	if err != nil {
		t.Fatal(err)
	}
	outputDir := t.TempDir()
	store, err := openDownloadStore(filepath.Join(t.TempDir(), "downloads.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item := video{ViewURL: server.URL + "/video", ViewKey: "test"}
	result := downloadVideo(context.Background(), client, store, item, outputDir, false)
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	if result.Bytes != int64(len(media)) {
		t.Fatalf("got %d bytes, want %d", result.Bytes, len(media))
	}
	contents, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != string(media) {
		t.Fatalf("downloaded contents %q, want %q", contents, media)
	}
	if _, err := os.Stat(filepath.Clean(result.Path + ".part")); !os.IsNotExist(err) {
		t.Fatalf("partial file still exists: %v", err)
	}

	if err := os.Remove(result.Path); err != nil {
		t.Fatal(err)
	}
	skipped := downloadVideo(context.Background(), client, store, item, outputDir, false)
	if skipped.Err != nil {
		t.Fatal(skipped.Err)
	}
	if !skipped.Skipped || skipped.SkipReason != "recorded in database" || skipped.Bytes != int64(len(media)) {
		t.Fatalf("unexpected skipped result: %#v", skipped)
	}
	if mediaRequests != 1 {
		t.Fatalf("got %d media requests, want 1", mediaRequests)
	}
}

func TestDownloadDirectSavesMediaFileAndReferer(t *testing.T) {
	media := []byte("direct download data")
	mediaRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/media.bin" {
			http.NotFound(response, request)
			return
		}
		if request.Referer() != "https://example.test/page" {
			http.Error(response, "missing referer", http.StatusForbidden)
			return
		}
		mediaRequests++
		_, _ = response.Write(media)
	}))
	defer server.Close()

	client, err := newHTTPClient("")
	if err != nil {
		t.Fatal(err)
	}
	outputDir := t.TempDir()
	store, err := openDownloadStore(filepath.Join(t.TempDir(), "downloads.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	result, err := downloadDirect(context.Background(), client, store, server.URL+"/media.bin", "https://example.test/page", outputDir, "custom.bin")
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != string(media) {
		t.Fatalf("downloaded contents %q, want %q", contents, media)
	}
	if err := os.Remove(result.Path); err != nil {
		t.Fatal(err)
	}
	skipped, err := downloadDirect(context.Background(), client, store, server.URL+"/media.bin", "https://example.test/page", outputDir, "custom.bin")
	if err != nil {
		t.Fatal(err)
	}
	if !skipped.Skipped || skipped.SkipReason != "recorded in database" || skipped.Bytes != int64(len(media)) {
		t.Fatalf("unexpected skipped result: %#v", skipped)
	}
	if mediaRequests != 1 {
		t.Fatalf("got %d media requests, want 1", mediaRequests)
	}
}
