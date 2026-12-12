package transcode

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestEngineStatusHandler_ReportsFFmpegAndStorageMode(t *testing.T) {
	queue := NewQueue(4)

	handler := EngineStatusHandler(queue, 3, true, "s3")

	req := httptest.NewRequest(http.MethodGet, "/engine/status", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	var resp StatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.FFmpegAvailable {
		t.Error("expected FFmpegAvailable=true")
	}
	if resp.StorageMode != "s3" {
		t.Errorf("expected storage mode s3, got %q", resp.StorageMode)
	}
	if resp.ActiveWorkers != 3 {
		t.Errorf("expected active workers 3, got %d", resp.ActiveWorkers)
	}
}

func TestEngineStatusHandler_CountsRecentFailuresOnly(t *testing.T) {
	queue := NewQueue(4)

	recent := &Job{ID: "recent-fail", Status: StatusFailed}
	now := time.Now()
	recent.CompletedAt = &now
	queue.Load(recent)

	old := &Job{ID: "old-fail", Status: StatusFailed}
	twoDaysAgo := time.Now().Add(-48 * time.Hour)
	old.CompletedAt = &twoDaysAgo
	queue.Load(old)

	ok := &Job{ID: "ok", Status: StatusComplete}
	queue.Load(ok)

	handler := EngineStatusHandler(queue, 1, false, "local")

	req := httptest.NewRequest(http.MethodGet, "/engine/status", nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	var resp StatusResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.FailedJobsLast != 1 {
		t.Errorf("expected 1 failed job in last 24h, got %d", resp.FailedJobsLast)
	}
}
