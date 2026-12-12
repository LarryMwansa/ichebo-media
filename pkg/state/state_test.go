package state

import (
	"path/filepath"
	"testing"
	"time"
)

func TestUploadSession_SaveLoadDelete(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	row := UploadSessionRow{
		ID: "sess1", RecordID: "rec1", TenantID: "ten1", Filename: "a.mp4",
		FileSizeBytes: 100, ChunkSize: 10, TotalChunks: 10, TempDir: "/tmp/x",
		Received: map[int]string{0: "sha256:a", 2: "sha256:b"},
	}
	if err := db.SaveUploadSession(row); err != nil {
		t.Fatal(err)
	}

	loaded, err := db.LoadUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 {
		t.Fatalf("expected 1 session, got %d", len(loaded))
	}
	got := loaded[0]
	if got.ID != "sess1" || got.RecordID != "rec1" || got.TotalChunks != 10 {
		t.Fatalf("unexpected row: %+v", got)
	}
	if got.Received[0] != "sha256:a" || got.Received[2] != "sha256:b" || len(got.Received) != 2 {
		t.Fatalf("unexpected received map: %+v", got.Received)
	}

	if err := db.DeleteUploadSession("sess1"); err != nil {
		t.Fatal(err)
	}
	loaded, err = db.LoadUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 0 {
		t.Fatalf("expected 0 sessions after delete, got %d", len(loaded))
	}
}

func TestUploadSession_SaveTwice_Upserts(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	row := UploadSessionRow{ID: "sess1", RecordID: "rec1", TenantID: "ten1", Filename: "a.mp4",
		FileSizeBytes: 100, ChunkSize: 10, TotalChunks: 10, TempDir: "/tmp/x", Received: map[int]string{}}
	if err := db.SaveUploadSession(row); err != nil {
		t.Fatal(err)
	}
	row.Received = map[int]string{0: "sha256:a"}
	if err := db.SaveUploadSession(row); err != nil {
		t.Fatal(err)
	}

	loaded, err := db.LoadUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 {
		t.Fatalf("expected upsert to keep exactly 1 row, got %d", len(loaded))
	}
	if loaded[0].Received[0] != "sha256:a" {
		t.Fatalf("expected the update to take effect, got %+v", loaded[0].Received)
	}
}

func TestJob_SaveLoad_RoundTrip(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().Truncate(time.Second).UTC()
	row := JobRow{
		ID: "job1", UploadID: "up1", RecordID: "rec1", TenantID: "ten1", Title: "t",
		RawObjectKey: "uploads/rec1/original.mp4", Profiles: []string{"720p", "480p"},
		Status: "processing", ProgressPct: 42, Error: "", CreatedAt: now,
		VideoURL: "", ThumbnailURL: "", DurationSeconds: 0,
	}
	if err := db.SaveJob(row); err != nil {
		t.Fatal(err)
	}

	jobs, err := db.LoadJobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(jobs))
	}
	got := jobs[0]
	if got.ID != "job1" || got.Status != "processing" || got.ProgressPct != 42 {
		t.Fatalf("unexpected job: %+v", got)
	}
	if len(got.Profiles) != 2 || got.Profiles[0] != "720p" {
		t.Fatalf("unexpected profiles: %+v", got.Profiles)
	}
	if !got.CreatedAt.Equal(now) {
		t.Fatalf("expected CreatedAt %v, got %v", now, got.CreatedAt)
	}
	if got.CompletedAt != nil {
		t.Fatalf("expected nil CompletedAt, got %v", got.CompletedAt)
	}
}

func TestJob_CompletedAt_RoundTrips(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().Truncate(time.Second).UTC()
	completed := now.Add(5 * time.Minute)
	row := JobRow{
		ID: "job2", Status: "complete", CreatedAt: now, CompletedAt: &completed,
		VideoURL: "https://video.ichebo.org/hls/rec1/index.m3u8",
	}
	if err := db.SaveJob(row); err != nil {
		t.Fatal(err)
	}

	jobs, err := db.LoadJobs()
	if err != nil {
		t.Fatal(err)
	}
	if jobs[0].CompletedAt == nil || !jobs[0].CompletedAt.Equal(completed) {
		t.Fatalf("expected CompletedAt %v, got %v", completed, jobs[0].CompletedAt)
	}
	if jobs[0].VideoURL != row.VideoURL {
		t.Fatalf("expected video URL to round-trip, got %q", jobs[0].VideoURL)
	}
}

func TestOpen_CreatesParentDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "dir", "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("expected Open to create missing parent dirs, got: %v", err)
	}
	defer db.Close()
}

func TestOpen_Reopen_PersistsAcrossConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")

	db1, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db1.SaveUploadSession(UploadSessionRow{ID: "sess1", Received: map[int]string{}}); err != nil {
		t.Fatal(err)
	}
	if err := db1.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	loaded, err := db2.LoadUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].ID != "sess1" {
		t.Fatalf("expected the session to survive a close/reopen, got %+v", loaded)
	}
}
