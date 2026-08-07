package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type storedDownload struct {
	Path  string
	Bytes int64
}

type downloadStore struct {
	db *sql.DB
}

func openDownloadStore(filename string) (*downloadStore, error) {
	database, err := sql.Open("sqlite3", filename)
	if err != nil {
		return nil, err
	}
	database.SetMaxOpenConns(1)

	store := &downloadStore{db: database}
	if _, err := database.Exec(`
		CREATE TABLE IF NOT EXISTS downloads (
			dedup_key TEXT PRIMARY KEY,
			source_url TEXT NOT NULL,
			output_path TEXT NOT NULL,
			bytes INTEGER NOT NULL,
			downloaded_at TEXT NOT NULL
		);
	`); err != nil {
		database.Close()
		return nil, fmt.Errorf("create download database: %w", err)
	}
	return store, nil
}

func (s *downloadStore) Close() error {
	if s == nil {
		return nil
	}
	return s.db.Close()
}

func (s *downloadStore) Find(dedupKey string) (storedDownload, bool, error) {
	if s == nil {
		return storedDownload{}, false, nil
	}

	var download storedDownload
	err := s.db.QueryRow(`SELECT output_path, bytes FROM downloads WHERE dedup_key = ?`, dedupKey).Scan(&download.Path, &download.Bytes)
	if errors.Is(err, sql.ErrNoRows) {
		return storedDownload{}, false, nil
	}
	if err != nil {
		return storedDownload{}, false, err
	}
	return download, true, nil
}

func (s *downloadStore) Record(dedupKey, sourceURL, outputPath string, bytes int64) error {
	if s == nil {
		return nil
	}
	_, err := s.db.Exec(`
		INSERT INTO downloads(dedup_key, source_url, output_path, bytes, downloaded_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(dedup_key) DO UPDATE SET
			source_url = excluded.source_url,
			output_path = excluded.output_path,
			bytes = excluded.bytes,
			downloaded_at = excluded.downloaded_at
	`, dedupKey, sourceURL, outputPath, bytes, time.Now().UTC().Format(time.RFC3339))
	return err
}
