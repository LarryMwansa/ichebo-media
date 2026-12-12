package webhook

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWebhook_SuccessOnFirstAttempt(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") == "" {
			t.Error("missing Authorization header")
		}
		if r.URL.Path != "/media/callbacks/transcode/" {
			t.Errorf("expected default callback path, got %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-key")
	err := client.NotifyTranscodeComplete(TranscodeCompletePayload{
		JobID:    "j1",
		RecordID: "r1",
		Status:   "complete",
	})
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}
}

func TestWebhook_CustomCallbackPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-key", "/custom/transcode/")
	if err := client.NotifyTranscodeComplete(TranscodeCompletePayload{JobID: "j1"}); err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if gotPath != "/custom/transcode/" {
		t.Fatalf("expected custom callback path, got %q", gotPath)
	}
}

func TestWebhook_NoURL_Noop(t *testing.T) {
	client := NewClient("", "key")
	if err := client.NotifyTranscodeComplete(TranscodeCompletePayload{JobID: "j2"}); err != nil {
		t.Fatalf("empty URL should be a no-op, got: %v", err)
	}
	if err := client.NotifyStreamStart(StreamStartPayload{StreamKey: "k"}); err != nil {
		t.Fatalf("empty URL should be a no-op for stream start, got: %v", err)
	}
	if err := client.NotifyStreamEnd(StreamEndPayload{StreamKey: "k"}); err != nil {
		t.Fatalf("empty URL should be a no-op for stream end, got: %v", err)
	}
}

func TestWebhook_StreamStart_PostsToStartPath(t *testing.T) {
	var gotPath string
	var gotBody StreamStartPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing or wrong Authorization header")
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-key")
	err := client.NotifyStreamStart(StreamStartPayload{StreamKey: "sk1", RecordID: "rec1", HLSURL: "https://cdn/live/sk1.m3u8"})
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if gotPath != "/media/callbacks/start/" {
		t.Fatalf("expected start path, got %q", gotPath)
	}
	if gotBody.StreamKey != "sk1" || gotBody.RecordID != "rec1" || gotBody.HLSURL != "https://cdn/live/sk1.m3u8" {
		t.Fatalf("unexpected payload: %+v", gotBody)
	}
}

func TestWebhook_StreamEnd_PostsToEndPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-key")
	if err := client.NotifyStreamEnd(StreamEndPayload{StreamKey: "sk1", RecordID: "rec1"}); err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if gotPath != "/media/callbacks/end/" {
		t.Fatalf("expected end path, got %q", gotPath)
	}
}

func TestWebhook_RetryOnFailure(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := &Client{
		webhookURL:   srv.URL,
		callbackPath: "/media/callbacks/transcode/",
		apiKey:       "key",
		httpClient:   &http.Client{},
	}
	// Shorten retry delays for test speed by calling doPost directly
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		body := []byte(`{"job_id":"j3"}`)
		if err := client.doPost(srv.URL, body); err != nil {
			lastErr = err
			continue
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		t.Fatalf("expected success after retries, got: %v", lastErr)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls, got %d", calls)
	}
}

func TestWebhook_ExhaustedRetries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := &Client{
		webhookURL:   srv.URL,
		callbackPath: "/media/callbacks/transcode/",
		apiKey:       "key",
		httpClient:   &http.Client{},
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		body := []byte(`{"job_id":"j4"}`)
		if err := client.doPost(srv.URL, body); err != nil {
			lastErr = err
		}
	}
	if lastErr == nil {
		t.Fatal("expected error after all retries fail")
	}
}
