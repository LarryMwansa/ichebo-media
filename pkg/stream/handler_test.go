package stream

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ichebo/media/pkg/webhook"
)

func TestHandler_Start_NotifiesDjango(t *testing.T) {
	received := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	registry := NewRegistry()
	archiver := NewArchiver(nil, "ffmpeg", t.TempDir(), nil)
	webhookCli := webhook.NewClient(srv.URL, "key")
	h := NewHandler(registry, archiver, webhookCli)

	body, _ := json.Marshal(StartRequest{StreamKey: "sk1", RecordID: "rec1", HLSBaseURL: "https://cdn/live/sk1"})
	req := httptest.NewRequest(http.MethodPost, "/engine/stream/start", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.Start(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	select {
	case path := <-received:
		if path != "/media/callbacks/start/" {
			t.Fatalf("expected start callback path, got %q", path)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Django start notification")
	}
}

func TestHandler_End_NotifiesDjango(t *testing.T) {
	received := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	registry := NewRegistry()
	registry.Start("sk2", "rec2", "ten2", "https://cdn/live/sk2")
	archiver := NewArchiver(nil, "/no/such/ffmpeg", t.TempDir(), nil)
	webhookCli := webhook.NewClient(srv.URL, "key")
	h := NewHandler(registry, archiver, webhookCli)

	body, _ := json.Marshal(EndRequest{StreamKey: "sk2"})
	req := httptest.NewRequest(http.MethodPost, "/engine/stream/end", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.End(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	select {
	case path := <-received:
		if path != "/media/callbacks/end/" {
			t.Fatalf("expected end callback path, got %q", path)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Django end notification")
	}
}

func TestHandler_NoWebhookClient_DoesNotPanic(t *testing.T) {
	registry := NewRegistry()
	archiver := NewArchiver(nil, "/no/such/ffmpeg", t.TempDir(), nil)
	h := NewHandler(registry, archiver, nil)

	body, _ := json.Marshal(StartRequest{StreamKey: "sk3", RecordID: "rec3"})
	req := httptest.NewRequest(http.MethodPost, "/engine/stream/start", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.Start(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", rec.Code)
	}
}
