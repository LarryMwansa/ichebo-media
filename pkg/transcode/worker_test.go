package transcode

import (
	"testing"
)

func TestProcess_LocalMode_MissingFFmpeg_StubsOutput(t *testing.T) {
	wp := NewWorkerPool(1, NewQueue(1), nil, nil, "/no/such/ffmpeg-binary", t.TempDir(), nil, true, nil)
	job := &Job{ID: "j1", RecordID: "rec1"}

	if err := wp.process(job); err != nil {
		t.Fatalf("expected local-mode stub to succeed, got: %v", err)
	}
	if job.Status != StatusComplete {
		t.Fatalf("expected job to be marked complete, got %q", job.Status)
	}
	if job.VideoURL == "" {
		t.Fatal("expected a stub video URL to be set")
	}
}

func TestProcess_NonLocalMode_MissingFFmpeg_Fails(t *testing.T) {
	wp := NewWorkerPool(1, NewQueue(1), nil, nil, "/no/such/ffmpeg-binary", t.TempDir(), nil, false, nil)
	job := &Job{ID: "j2", RecordID: "rec2"}

	err := wp.process(job)
	if err == nil {
		t.Fatal("expected an error outside local mode when ffmpeg is missing")
	}
	if job.Status == StatusComplete {
		t.Fatal("job must not be marked complete when ffmpeg is missing outside local mode")
	}
}
