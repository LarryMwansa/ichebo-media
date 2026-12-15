// Package state persists in-flight upload sessions and transcode jobs to a
// local SQLite file so a restart (deploy, crash, OOM) does not silently drop
// them — previously both lived only in memory (upload.Registry, transcode.Queue)
// and a restart mid-upload or mid-transcode lost all record of it; Django
// would wait forever for a webhook that could now never arrive, and a chunk
// PUT referencing the old upload_id would just 404.
//
// Deliberately simple: two tables, upsert-on-write, load-everything-on-boot.
// No migrations framework — the schema is small and stable enough that a
// CREATE TABLE IF NOT EXISTS is sufficient.
package state

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// UploadSessionRow mirrors the fields of upload.Session needed to fully
// reconstruct it after a restart.
type UploadSessionRow struct {
	ID            string
	RecordID      string
	TenantID      string
	Filename      string
	FileSizeBytes int64
	ChunkSize     int64
	TotalChunks   int
	TempDir       string
	Received      map[int]string // chunk index -> checksum
}

// JobRow mirrors the fields of transcode.Job needed to fully reconstruct it
// after a restart.
type JobRow struct {
	ID              string
	UploadID        string
	RecordID        string
	TenantID        string
	Title           string
	RawObjectKey    string
	Profiles        []string
	Status          string
	ProgressPct     int
	Error           string
	CreatedAt       time.Time
	CompletedAt     *time.Time
	VideoURL        string
	ThumbnailURL    string
	MP4URL          string
	DurationSeconds int
	Visibility      string // "public" (default) or "private"
}

// DB wraps the SQLite connection used for persistence.
type DB struct {
	sql *sql.DB
}

// Open creates (or reopens) the state database at path, creating its parent
// directory and tables as needed.
func Open(path string) (*DB, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("state: create dir for %s: %w", path, err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("state: open %s: %w", path, err)
	}
	// SQLite only tolerates one writer at a time; a single connection keeps
	// every write serialised instead of racing across pool connections.
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS upload_sessions (
			id              TEXT PRIMARY KEY,
			record_id       TEXT NOT NULL,
			tenant_id       TEXT NOT NULL,
			filename        TEXT NOT NULL,
			file_size_bytes INTEGER NOT NULL,
			chunk_size      INTEGER NOT NULL,
			total_chunks    INTEGER NOT NULL,
			temp_dir        TEXT NOT NULL,
			received_json   TEXT NOT NULL
		)
	`); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: create upload_sessions: %w", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS transcode_jobs (
			id                TEXT PRIMARY KEY,
			upload_id         TEXT NOT NULL,
			record_id         TEXT NOT NULL,
			tenant_id         TEXT NOT NULL,
			title             TEXT NOT NULL,
			raw_object_key    TEXT NOT NULL,
			profiles_json     TEXT NOT NULL,
			status            TEXT NOT NULL,
			progress_pct      INTEGER NOT NULL,
			error             TEXT NOT NULL,
			created_at        TEXT NOT NULL,
			completed_at      TEXT,
			video_url         TEXT NOT NULL,
			thumbnail_url     TEXT NOT NULL,
			mp4_url           TEXT NOT NULL DEFAULT '',
			duration_seconds  INTEGER NOT NULL
		)
	`); err != nil {
		db.Close()
		return nil, fmt.Errorf("state: create transcode_jobs: %w", err)
	}
	// Forward migration: visibility column (public by default).
	if _, err := db.Exec(`ALTER TABLE transcode_jobs ADD COLUMN visibility TEXT NOT NULL DEFAULT 'public'`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		db.Close()
		return nil, fmt.Errorf("state: add visibility column: %w", err)
	}
	// Defensive forward migration for a table created before mp4_url existed.
	// SQLite has no "ADD COLUMN IF NOT EXISTS"; ignore the "duplicate column"
	// error that means it's already there.
	if _, err := db.Exec(`ALTER TABLE transcode_jobs ADD COLUMN mp4_url TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		db.Close()
		return nil, fmt.Errorf("state: migrate transcode_jobs.mp4_url: %w", err)
	}

	return &DB{sql: db}, nil
}

// Close releases the underlying SQLite connection.
func (d *DB) Close() error {
	return d.sql.Close()
}

// SaveUploadSession upserts one session row.
func (d *DB) SaveUploadSession(row UploadSessionRow) error {
	receivedJSON, err := json.Marshal(row.Received)
	if err != nil {
		return fmt.Errorf("state: marshal received chunks: %w", err)
	}
	_, err = d.sql.Exec(`
		INSERT INTO upload_sessions
			(id, record_id, tenant_id, filename, file_size_bytes, chunk_size, total_chunks, temp_dir, received_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			record_id=excluded.record_id, tenant_id=excluded.tenant_id, filename=excluded.filename,
			file_size_bytes=excluded.file_size_bytes, chunk_size=excluded.chunk_size,
			total_chunks=excluded.total_chunks, temp_dir=excluded.temp_dir, received_json=excluded.received_json
	`, row.ID, row.RecordID, row.TenantID, row.Filename, row.FileSizeBytes, row.ChunkSize, row.TotalChunks, row.TempDir, string(receivedJSON))
	if err != nil {
		return fmt.Errorf("state: save upload session %s: %w", row.ID, err)
	}
	return nil
}

// DeleteUploadSession removes a session row (called once an upload completes
// or is abandoned — there is nothing left worth reloading).
func (d *DB) DeleteUploadSession(id string) error {
	_, err := d.sql.Exec(`DELETE FROM upload_sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("state: delete upload session %s: %w", id, err)
	}
	return nil
}

// LoadUploadSessions returns every persisted session, for reconstruction on boot.
func (d *DB) LoadUploadSessions() ([]UploadSessionRow, error) {
	rows, err := d.sql.Query(`
		SELECT id, record_id, tenant_id, filename, file_size_bytes, chunk_size, total_chunks, temp_dir, received_json
		FROM upload_sessions
	`)
	if err != nil {
		return nil, fmt.Errorf("state: load upload sessions: %w", err)
	}
	defer rows.Close()

	var out []UploadSessionRow
	for rows.Next() {
		var row UploadSessionRow
		var receivedJSON string
		if err := rows.Scan(&row.ID, &row.RecordID, &row.TenantID, &row.Filename,
			&row.FileSizeBytes, &row.ChunkSize, &row.TotalChunks, &row.TempDir, &receivedJSON); err != nil {
			return nil, fmt.Errorf("state: scan upload session: %w", err)
		}
		row.Received = map[int]string{}
		if receivedJSON != "" {
			if err := json.Unmarshal([]byte(receivedJSON), &row.Received); err != nil {
				return nil, fmt.Errorf("state: unmarshal received chunks for %s: %w", row.ID, err)
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// SaveJob upserts one transcode job row.
func (d *DB) SaveJob(row JobRow) error {
	profilesJSON, err := json.Marshal(row.Profiles)
	if err != nil {
		return fmt.Errorf("state: marshal profiles: %w", err)
	}
	var completedAt sql.NullString
	if row.CompletedAt != nil {
		completedAt = sql.NullString{String: row.CompletedAt.Format(time.RFC3339), Valid: true}
	}
	_, err = d.sql.Exec(`
		INSERT INTO transcode_jobs
			(id, upload_id, record_id, tenant_id, title, raw_object_key, profiles_json,
			 status, progress_pct, error, created_at, completed_at, video_url, thumbnail_url, mp4_url, duration_seconds, visibility)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			upload_id=excluded.upload_id, record_id=excluded.record_id, tenant_id=excluded.tenant_id,
			title=excluded.title, raw_object_key=excluded.raw_object_key, profiles_json=excluded.profiles_json,
			status=excluded.status, progress_pct=excluded.progress_pct, error=excluded.error,
			created_at=excluded.created_at, completed_at=excluded.completed_at,
			video_url=excluded.video_url, thumbnail_url=excluded.thumbnail_url, mp4_url=excluded.mp4_url,
			duration_seconds=excluded.duration_seconds, visibility=excluded.visibility
	`, row.ID, row.UploadID, row.RecordID, row.TenantID, row.Title, row.RawObjectKey, string(profilesJSON),
		row.Status, row.ProgressPct, row.Error, row.CreatedAt.Format(time.RFC3339), completedAt,
		row.VideoURL, row.ThumbnailURL, row.MP4URL, row.DurationSeconds, visibilityOrPublic(row.Visibility))
	if err != nil {
		return fmt.Errorf("state: save job %s: %w", row.ID, err)
	}
	return nil
}

// LoadJobs returns every persisted transcode job, for reconstruction on boot.
func (d *DB) LoadJobs() ([]JobRow, error) {
	rows, err := d.sql.Query(`
		SELECT id, upload_id, record_id, tenant_id, title, raw_object_key, profiles_json,
		       status, progress_pct, error, created_at, completed_at, video_url, thumbnail_url, mp4_url, duration_seconds, visibility
		FROM transcode_jobs
	`)
	if err != nil {
		return nil, fmt.Errorf("state: load jobs: %w", err)
	}
	defer rows.Close()

	var out []JobRow
	for rows.Next() {
		var row JobRow
		var profilesJSON, createdAt string
		var completedAt sql.NullString
		if err := rows.Scan(&row.ID, &row.UploadID, &row.RecordID, &row.TenantID, &row.Title,
			&row.RawObjectKey, &profilesJSON, &row.Status, &row.ProgressPct, &row.Error,
			&createdAt, &completedAt, &row.VideoURL, &row.ThumbnailURL, &row.MP4URL, &row.DurationSeconds, &row.Visibility); err != nil {
			return nil, fmt.Errorf("state: scan job: %w", err)
		}
		if err := json.Unmarshal([]byte(profilesJSON), &row.Profiles); err != nil {
			return nil, fmt.Errorf("state: unmarshal profiles for %s: %w", row.ID, err)
		}
		if t, err := time.Parse(time.RFC3339, createdAt); err == nil {
			row.CreatedAt = t
		}
		if completedAt.Valid {
			if t, err := time.Parse(time.RFC3339, completedAt.String); err == nil {
				row.CompletedAt = &t
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func visibilityOrPublic(v string) string {
	if v == "private" {
		return v
	}
	return "public"
}
