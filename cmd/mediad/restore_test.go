package main

import (
	"path/filepath"
	"testing"

	"github.com/ichebo/media/pkg/state"
	"github.com/ichebo/media/pkg/transcode"
	"github.com/ichebo/media/pkg/upload"
)

func TestRestoreState_RequeuesQueuedAndProcessingJobs(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.SaveJob(state.JobRow{ID: "queued1", Status: transcode.StatusQueued}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveJob(state.JobRow{ID: "processing1", Status: transcode.StatusProcessing}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveJob(state.JobRow{ID: "complete1", Status: transcode.StatusComplete, VideoURL: "https://x/index.m3u8"}); err != nil {
		t.Fatal(err)
	}

	registry := upload.NewRegistry()
	queue := transcode.NewQueue(10)
	restoreState(db, registry, queue)

	// Both queued1 and processing1 should have been re-enqueued as queued,
	// and be pullable from the dispatch channel.
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		job := <-queue.Chan()
		seen[job.ID] = true
		if job.Status != transcode.StatusQueued {
			t.Fatalf("expected %s to be reset to queued, got %q", job.ID, job.Status)
		}
	}
	if !seen["queued1"] || !seen["processing1"] {
		t.Fatalf("expected both in-flight jobs to be re-queued, got %v", seen)
	}

	// complete1 must be loaded for status lookups but not re-dispatched.
	got, err := queue.Get("complete1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != transcode.StatusComplete || got.VideoURL != "https://x/index.m3u8" {
		t.Fatalf("unexpected restored terminal job: %+v", got)
	}
	select {
	case j := <-queue.Chan():
		t.Fatalf("terminal job must not be dispatched to a worker, got %+v", j)
	default:
	}
}

func TestRestoreState_RestoresUploadSessions(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.SaveUploadSession(state.UploadSessionRow{
		ID: "sess1", RecordID: "rec1", TotalChunks: 3, Received: map[int]string{0: "sha256:a"},
	}); err != nil {
		t.Fatal(err)
	}

	registry := upload.NewRegistry()
	queue := transcode.NewQueue(10)
	restoreState(db, registry, queue)

	session, err := registry.Get("sess1")
	if err != nil {
		t.Fatal(err)
	}
	if session.RecordID != "rec1" || session.TotalChunks != 3 {
		t.Fatalf("unexpected restored session: %+v", session)
	}
	if checksum, ok := session.ChecksumFor(0); !ok || checksum != "sha256:a" {
		t.Fatalf("expected chunk 0's checksum to survive restore, got %q (%v)", checksum, ok)
	}
}

func TestRestoreState_EmptyDB_NoOp(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	registry := upload.NewRegistry()
	queue := transcode.NewQueue(10)
	restoreState(db, registry, queue) // must not panic on an empty database
}
