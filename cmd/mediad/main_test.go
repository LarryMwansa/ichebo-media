package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func okHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

func TestRequireAPIKey_MissingHeader_Rejected(t *testing.T) {
	h := requireAPIKey("secret", okHandler)
	req := httptest.NewRequest(http.MethodGet, "/engine/status", nil)
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestRequireAPIKey_WrongKey_Rejected(t *testing.T) {
	h := requireAPIKey("secret", okHandler)
	req := httptest.NewRequest(http.MethodGet, "/engine/status", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestRequireAPIKey_CorrectKey_Accepted(t *testing.T) {
	h := requireAPIKey("secret", okHandler)
	req := httptest.NewRequest(http.MethodGet, "/engine/status", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestRequireAPIKey_NoBearerPrefix_Rejected(t *testing.T) {
	h := requireAPIKey("secret", okHandler)
	req := httptest.NewRequest(http.MethodGet, "/engine/status", nil)
	req.Header.Set("Authorization", "secret") // missing the "Bearer " prefix
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestWithCORS_KnownOrigin_Allowed(t *testing.T) {
	h := withCORS("https://workspace.ichebo.org,https://paraclete.ichebo.org", okHandler)
	req := httptest.NewRequest(http.MethodPost, "/engine/upload/init", nil)
	req.Header.Set("Origin", "https://workspace.ichebo.org")
	rec := httptest.NewRecorder()
	h(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://workspace.ichebo.org" {
		t.Fatalf("expected allow-origin to echo the matched origin, got %q", got)
	}
}

func TestWithCORS_UnknownOrigin_NoHeaderNoFallback(t *testing.T) {
	// Regression guard: this used to fall back to the first configured
	// origin for any unrecognised Origin, which made the preflight look
	// permissive for origins never actually approved.
	h := withCORS("https://workspace.ichebo.org,https://paraclete.ichebo.org", okHandler)
	req := httptest.NewRequest(http.MethodPost, "/engine/upload/init", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	rec := httptest.NewRecorder()
	h(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected no allow-origin header for an unrecognised origin, got %q", got)
	}
}

func TestWithCORS_OptionsPreflight_NoAuthRequired(t *testing.T) {
	// OPTIONS preflight must never require the API key, even on a route
	// whose real method is wrapped in requireAPIKey.
	h := withCORS("https://workspace.ichebo.org", requireAPIKey("secret", okHandler))
	req := httptest.NewRequest(http.MethodOptions, "/engine/upload/init", nil)
	req.Header.Set("Origin", "https://workspace.ichebo.org")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for unauthenticated preflight, got %d", rec.Code)
	}
}
