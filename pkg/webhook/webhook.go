package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// TranscodeCompletePayload is sent to Django when a transcode job finishes.
type TranscodeCompletePayload struct {
	JobID           string           `json:"job_id"`
	RecordID        string           `json:"record_id"`
	TenantID        string           `json:"tenant_id"`
	Title           string           `json:"title,omitempty"`
	Status          string           `json:"status"`
	VideoURL        string           `json:"video_url"`
	ThumbnailURL    string           `json:"thumbnail_url"`
	MP4URL          string           `json:"mp4_url,omitempty"`
	DurationSeconds int              `json:"duration_seconds"`
	QualityVariants []QualityVariant `json:"quality_variants"`
	FileSizeBytes   int64            `json:"file_size_bytes"`
	Visibility      string           `json:"visibility,omitempty"`
}

// QualityVariant describes one quality level in the transcode result.
type QualityVariant struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// StreamStartPayload is sent to Django when MediaMTX signals a broadcast has
// started — POST {webhookURL}/media/callbacks/start/. hls_url is the live
// playback URL for this stream's session.
type StreamStartPayload struct {
	StreamKey string `json:"stream_key"`
	RecordID  string `json:"record_id"`
	HLSURL    string `json:"hls_url"`
}

// StreamEndPayload is sent to Django when a broadcast ends — POST
// {webhookURL}/media/callbacks/end/.
type StreamEndPayload struct {
	StreamKey string `json:"stream_key"`
	RecordID  string `json:"record_id"`
}

// Client sends webhook notifications to the Django backend.
type Client struct {
	webhookURL   string
	callbackPath string // path for transcode/archive completion notices
	apiKey       string
	httpClient   *http.Client
}

// NewClient builds a webhook Client. callbackPath is the path appended to
// webhookURL for transcode/archive completion notices — configurable via
// MEDIA_DJANGO_CALLBACK_PATH (see pkg/config); omit it, or pass "", to keep
// the default "/media/callbacks/transcode/".
func NewClient(webhookURL, apiKey string, callbackPath ...string) *Client {
	path := "/media/callbacks/transcode/"
	if len(callbackPath) > 0 && callbackPath[0] != "" {
		path = callbackPath[0]
	}
	return &Client{
		webhookURL:   webhookURL,
		callbackPath: path,
		apiKey:       apiKey,
		httpClient:   &http.Client{Timeout: 15 * time.Second},
	}
}

// NotifyTranscodeComplete POSTs the transcode result to Django with retry/backoff.
func (c *Client) NotifyTranscodeComplete(payload TranscodeCompletePayload) error {
	if c.webhookURL == "" {
		return nil // local dev — no Django to notify
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("webhook: marshal payload: %w", err)
	}
	return c.postWithRetry(c.webhookURL+c.callbackPath, body)
}

// NotifyStreamStart POSTs the broadcast-start notice to Django with retry/backoff.
func (c *Client) NotifyStreamStart(payload StreamStartPayload) error {
	if c.webhookURL == "" {
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("webhook: marshal payload: %w", err)
	}
	return c.postWithRetry(c.webhookURL+"/media/callbacks/start/", body)
}

// NotifyStreamEnd POSTs the broadcast-end notice to Django with retry/backoff.
func (c *Client) NotifyStreamEnd(payload StreamEndPayload) error {
	if c.webhookURL == "" {
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("webhook: marshal payload: %w", err)
	}
	return c.postWithRetry(c.webhookURL+"/media/callbacks/end/", body)
}

func (c *Client) postWithRetry(url string, body []byte) error {
	delays := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}
	var lastErr error
	for attempt := 0; attempt <= len(delays); attempt++ {
		if attempt > 0 {
			time.Sleep(delays[attempt-1])
		}
		if err := c.doPost(url, body); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("webhook: all retries exhausted: %w", lastErr)
}

func (c *Client) doPost(url string, body []byte) error {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook: unexpected status %d", resp.StatusCode)
	}
	return nil
}
