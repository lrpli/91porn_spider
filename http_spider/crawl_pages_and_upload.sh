#!/usr/bin/env bash

set -Eeuo pipefail

START_PAGE="${START_PAGE:-1}"
END_PAGE="${END_PAGE:-1}"
SLEEP_SECONDS="${SLEEP_SECONDS:-60}"
DOWNLOAD_DIR="${DOWNLOAD_DIR:-./downloads}"
CURRENT_MONTH="${CURRENT_MONTH:-$(date +%m)}"
REMOTE_DIR="${REMOTE_DIR:-gd:/91/${CURRENT_MONTH}}"
SPIDER_BIN="${SPIDER_BIN:-./spider91-http}"
PARALLEL_DOWNLOADS="${PARALLEL_DOWNLOADS:-2}"
VIDEOS_PER_PAGE="${VIDEOS_PER_PAGE:-30}"

if ! [[ "$START_PAGE" =~ ^[0-9]+$ && "$END_PAGE" =~ ^[0-9]+$ && "$SLEEP_SECONDS" =~ ^[0-9]+$ ]]; then
	echo "START_PAGE, END_PAGE, and SLEEP_SECONDS must be non-negative integers." >&2
	exit 2
fi
if (( START_PAGE > END_PAGE )); then
	echo "START_PAGE must not be greater than END_PAGE." >&2
	exit 2
fi
if [[ ! -x "$SPIDER_BIN" ]]; then
	echo "Spider executable not found or not executable: $SPIDER_BIN" >&2
	exit 1
fi
if ! command -v fclone >/dev/null 2>&1; then
	echo "fclone was not found in PATH." >&2
	exit 1
fi

mkdir -p "$DOWNLOAD_DIR"

for ((page = START_PAGE; page <= END_PAGE; page++)); do
	page_url="https://www.91porn.com/index.php"

	echo "[$(date '+%F %T')] Downloading page $page: $page_url"
	"$SPIDER_BIN" \
		-u "$page_url" \
		-limit "$VIDEOS_PER_PAGE" \
		-t "$PARALLEL_DOWNLOADS" \
		-o "$DOWNLOAD_DIR"

	echo "[$(date '+%F %T')] Uploading $DOWNLOAD_DIR to $REMOTE_DIR"
	fclone copy -v "${DOWNLOAD_DIR%/}/" "$REMOTE_DIR"

	echo "[$(date '+%F %T')] Upload succeeded; clearing $DOWNLOAD_DIR"
	find "$DOWNLOAD_DIR" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +

	if (( page < END_PAGE && SLEEP_SECONDS > 0 )); then
		echo "[$(date '+%F %T')] Sleeping ${SLEEP_SECONDS}s before page $((page + 1))"
		sleep "$SLEEP_SECONDS"
	fi
done

echo "[$(date '+%F %T')] Finished pages ${START_PAGE}-${END_PAGE}."
