package transcode

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ichebo/media/pkg/webhook"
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

func TestNotifyDjango_QualityVariantsIsEmptySliceNotNull(t *testing.T) {
	var body string
	fakeDjango := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		r.Body.Read(buf)
		body = string(buf)
		w.WriteHeader(http.StatusOK)
	}))
	defer fakeDjango.Close()

	webhookCli := webhook.NewClient(fakeDjango.URL, "test-key")
	wp := NewWorkerPool(1, NewQueue(1), nil, nil, "ffmpeg", t.TempDir(), webhookCli, true, nil)
	job := &Job{ID: "j3", RecordID: "rec3", Status: StatusComplete}

	wp.notifyDjango(job, "https://video.example/index.m3u8", "https://video.example/thumb.jpg", "https://video.example/video.mp4", 42)

	if !strings.Contains(body, `"quality_variants":[]`) {
		t.Fatalf("expected quality_variants to serialize as [], got body: %s", body)
	}
	if strings.Contains(body, `"quality_variants":null`) {
		t.Fatal("quality_variants must not serialize as null")
	}
}
