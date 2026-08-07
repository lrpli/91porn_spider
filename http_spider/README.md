# HTTP Spider

独立的纯 HTTP 视频抓取器：不依赖 Chrome、Chromium、`chromedp` 或外部 `curl`。它请求列表页或视频页，优先解码页面的 `strencode2("...")` 字段获取播放器真实地址；字段不存在时再回退解析 HTML 中的 `<source>` 地址，并将媒体保存到本地。

## 构建

需要 Go 1.26+：

```bash
go mod tidy
go build -o spider91-http .
```

## 使用

先只检查页面解析和直链发现：

```bash
./spider91-http -dry-run -limit 1
```

下载列表页中的前两个视频到本地目录：

```bash
./spider91-http -u 'https://www.91porn.com/v.php?next=watch&page=1' -limit 2 -t 2 -o ./downloads
```

下载单个视频页：

```bash
./spider91-http -u 'https://www.91porn.com/view_video.php?viewkey=YOUR_VIEWKEY' -o ./downloads
```

直接下载已知的媒体 URL（跳过页面抓取）：

```bash
./spider91-http -download-url 'https://media.example/video.mp4?token=VALUE' -o ./downloads
```

需要防盗链请求头时，指定来源页面；`-name` 可指定最终文件名：

```bash
./spider91-http \
  -download-url 'https://media.example/video.mp4?token=VALUE' \
  -referer 'https://www.91porn.com/view_video.php?viewkey=YOUR_VIEWKEY' \
  -name 'my-video.mp4' \
  -o ./downloads
```

可选代理支持 `http://`、`https://`、`socks5://` 和 `socks5h://`：

```bash
./spider91-http -p 'socks5://127.0.0.1:1080' -limit 1
```

下载会先写入 `.part` 临时文件，成功后才原子重命名为最终文件。签名直链可能会过期，因此程序会在下载前即时请求视频页。

如果最终文件已存在、是普通文件且大小大于 0，程序会跳过该视频，不再重复请求媒体地址。零字节文件和 `.part` 临时文件不会被视为已下载完成。

默认还会在当前目录维护 `.spider91-http.db`：页面模式按 `viewkey`、直链模式按 URL 的 SHA-256 记录成功下载。即使上传后删除了 `downloads/` 内的文件，后续运行再次遇到同一记录仍会跳过。可用 `-db /path/to/downloads.db` 指定数据库路径，或用 `-no-db` 只保留文件级跳过。

## 分页下载并上传

`crawl_pages_and_upload.sh` 会依次下载 `category=longer` 的第 1–10 页。每一页下载完成后，它会执行 `fclone copy -v downloads/ ustc:/9`；只有上传成功才会清空本地 `downloads/`，随后等待 60 秒再处理下一页。

```bash
./crawl_pages_and_upload.sh
```

可通过环境变量调整范围、间隔和目标位置：

```bash
START_PAGE=1 END_PAGE=20 SLEEP_SECONDS=120 REMOTE_DIR='ustc:/9' ./crawl_pages_and_upload.sh
```
