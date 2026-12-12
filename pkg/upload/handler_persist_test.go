package upload

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ichebo/media/pkg/state"
)

func TestHandler_InitUpload_PersistsSession(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	h := NewHandler(NewRegistry(), nil, t.TempDir(), db)

	body, _ := json.Marshal(InitRequest{Filename: "a.mp4", FileSizeBytes: 15 * 1024 * 1024, RecordID: "rec1"})
	req := httptest.NewRequest(http.MethodPost, "/engine/upload/init", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.InitUpload(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rows, err := db.LoadUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 persisted session, got %d", len(rows))
	}
	if rows[0].RecordID != "rec1" {
		t.Fatalf("unexpected persisted row: %+v", rows[0])
	}
}

func TestHandler_ReceiveChunk_PersistsProgress(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	registry := NewRegistry()
	h := NewHandler(registry, nil, t.TempDir(), db)

	session := registry.Create("sess1", "rec1", "ten1", "a.mp4", 5*1024*1024, 5*1024*1024)
	session.TempDir = t.TempDir()

	req := httptest.NewRequest(http.MethodPut, "/engine/upload/sess1/chunk/0", bytes.NewReader([]byte("hello")))
	rec := httptest.NewRecorder()
	h.ReceiveChunk(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rows, err := db.LoadUploadSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(rows[0].Received) != 1 {
		t.Fatalf("expected the received chunk to be persisted, got %+v", rows)
	}
}

func TestHandler_WithoutStore_DoesNotPanic(t *testing.T) {
	h := NewHandler(NewRegistry(), nil, t.TempDir(), nil)

	body, _ := json.Marshal(InitRequest{Filename: "a.mp4", FileSizeBytes: 1024, RecordID: "rec1"})
	req := httptest.NewRequest(http.MethodPost, "/engine/upload/init", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.InitUpload(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 even without a store, got %d", rec.Code)
	}
}
