package main

// End-to-end local-mode test for item 9 of the media-engine renovation:
// init -> chunk -> complete -> transcode -> Django callback, using the same
// handler/worker wiring main() uses, driven over real HTTP against an
// httptest server. Skips cleanly if ffmpeg is not on PATH, since there is
// nothing to transcode without it.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ichebo/media/pkg/storage"
	"github.com/ichebo/media/pkg/transcode"
	"github.com/ichebo/media/pkg/upload"
	"github.com/ichebo/media/pkg/webhook"
)

func runEndToEnd(t *testing.T, visibility string) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found on PATH — skipping end-to-end transcode test")
	}

	// A fake Django that captures the transcode-complete callback.
	callbackCh := make(chan webhook.TranscodeCompletePayload, 1)
	fakeDjango := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/media/callbacks/transcode/" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		var payload webhook.TranscodeCompletePayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		callbackCh <- payload
		w.WriteHeader(http.StatusOK)
	}))
	defer fakeDjango.Close()

	tempDir := t.TempDir()
	uploadStore, err := storage.NewLocalStore(tempDir + "/upload")
	if err != nil {
		t.Fatalf("new upload store: %v", err)
	}
	deliveryStore, err := storage.NewLocalStore(tempDir + "/delivery")
	if err != nil {
		t.Fatalf("new delivery store: %v", err)
	}

	registry := upload.NewRegistry()
	uploadHandler := upload.NewHandler(registry, uploadStore, tempDir, nil)

	queue := transcode.NewQueue(10)
	webhookCli := webhook.NewClient(fakeDjango.URL, "test-key")
	pool := transcode.NewWorkerPool(1, queue, uploadStore, deliveryStore, ffmpegPath, tempDir, webhookCli, true, nil)
	pool.SetPrivateBaseURL("https://video.test/p")
	pool.Start()
	transcodeHandler := transcode.NewHandler(queue, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/engine/upload/init", uploadHandler.InitUpload)
	mux.HandleFunc("/engine/upload/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			uploadHandler.ReceiveChunk(w, r)
		case http.MethodPost:
			uploadHandler.CompleteUpload(w, r)
		}
	})
	mux.HandleFunc("/engine/transcode", transcodeHandler.StartTranscode)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	clip := generateTinyClip(t, ffmpegPath)

	// init
	initBody, _ := json.Marshal(upload.InitRequest{
		Filename:       "clip.mp4",
		FileSizeBytes:  int64(len(clip)),
		RecordID:       "e2e-record-1",
		TenantID:       "e2e-tenant",
		ChunkSizeBytes: int64(len(clip)), // single chunk
	})
	resp, err := http.Post(srv.URL+"/engine/upload/init", "application/json", bytes.NewReader(initBody))
	if err != nil {
		t.Fatalf("init request: %v", err)
	}
	var initResp upload.InitResponse
	if err := json.NewDecoder(resp.Body).Decode(&initResp); err != nil {
		t.Fatalf("decode init response: %v", err)
	}
	resp.Body.Close()
	if initResp.UploadID == "" {
		t.Fatal("expected a non-empty upload_id")
	}

	// chunk
	chunkURL := fmt.Sprintf("%s/engine/upload/%s/chunk/0", srv.URL, initResp.UploadID)
	req, _ := http.NewRequest(http.MethodPut, chunkURL, bytes.NewReader(clip))
	chunkResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("chunk request: %v", err)
	}
	var chunkRespBody upload.ChunkResponse
	json.NewDecoder(chunkResp.Body).Decode(&chunkRespBody)
	chunkResp.Body.Close()
	if !chunkRespBody.Received {
		t.Fatal("expected chunk to be received")
	}

	// complete
	completeBody, _ := json.Marshal(upload.CompleteRequest{
		ChunkChecksums: []struct {
			N        int    `json:"n"`
			Checksum string `json:"checksum"`
		}{{N: 0, Checksum: chunkRespBody.Checksum}},
	})
	completeURL := fmt.Sprintf("%s/engine/upload/%s/complete", srv.URL, initResp.UploadID)
	completeResp, err := http.Post(completeURL, "application/json", bytes.NewReader(completeBody))
	if err != nil {
		t.Fatalf("complete request: %v", err)
	}
	var completeRespBody upload.CompleteResponse
	json.NewDecoder(completeResp.Body).Decode(&completeRespBody)
	completeResp.Body.Close()
	if completeRespBody.RawObjectKey == "" {
		t.Fatal("expected a raw_object_key")
	}

	// transcode — one small profile only, to keep the test fast.
	transcodeBody, _ := json.Marshal(transcode.TranscodeRequest{
		RecordID:        "e2e-record-1",
		RawObjectKey:    completeRespBody.RawObjectKey,
		TenantID:        "e2e-tenant",
		Title:           "End to end test clip",
		QualityProfiles: []string{"audio"},
		Visibility:      visibility,
	})
	transcodeResp, err := http.Post(srv.URL+"/engine/transcode", "application/json", bytes.NewReader(transcodeBody))
	if err != nil {
		t.Fatalf("transcode request: %v", err)
	}
	var transcodeRespBody transcode.TranscodeResponse
	json.NewDecoder(transcodeResp.Body).Decode(&transcodeRespBody)
	transcodeResp.Body.Close()
	if transcodeRespBody.JobID == "" {
		t.Fatal("expected a job_id")
	}

	select {
	case payload := <-callbackCh:
		if payload.Status != transcode.StatusComplete {
			t.Errorf("expected status %q, got %q", transcode.StatusComplete, payload.Status)
		}
		if payload.VideoURL == "" {
			t.Error("expected a non-empty video_url")
		}
		if payload.ThumbnailURL == "" {
			t.Error("expected a non-empty thumbnail_url")
		}
		if payload.MP4URL == "" {
			t.Fatal("expected a non-empty mp4_url")
		}
		if visibility == "private" {
			if !strings.HasPrefix(payload.MP4URL, "https://video.test/p/videos/e2e-record-1/") || payload.Visibility != "private" {
				t.Errorf("private job must report unsigned private addresses, got %q (visibility %q)", payload.MP4URL, payload.Visibility)
			}
			if payload.VideoURL != payload.MP4URL || strings.Contains(payload.VideoURL, ".m3u8") {
				t.Errorf("private job must not publish HLS, got video_url %q", payload.VideoURL)
			}
			if _, err := os.Stat(tempDir + "/delivery/private/videos/e2e-record-1/video.mp4"); err != nil {
				t.Errorf("private mp4 must be stored under private/: %v", err)
			}
			if _, err := os.Stat(tempDir + "/delivery/videos/e2e-record-1/video.mp4"); err == nil {
				t.Error("private video must not be stored in the public videos/ prefix")
			}
			return
		}
		assertMP4PlaysWithFaststart(t, ffmpegPath, strings.TrimPrefix(payload.MP4URL, "file://"))
		// duration_seconds may legitimately be 0 for this tiny synthetic
		// clip if ffprobe can't read a sensible duration from it; only
		// check it is present in the decoded struct (always true for int),
		// so there is nothing further to assert here beyond status/URLs.
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for Django callback")
	}
}

// generateTinyClip renders a ~1 second, tiny test video with ffmpeg so the
// upload/transcode pipeline has a real file to work with.
func generateTinyClip(t *testing.T, ffmpegPath string) []byte {
	t.Helper()
	dir := t.TempDir()
	outPath := dir + "/clip.mp4"
	cmd := exec.Command(ffmpegPath,
		"-f", "lavfi", "-i", "testsrc=duration=1:size=64x64:rate=5",
		"-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono",
		"-shortest", "-y", outPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate test clip: %v\n%s", err, out)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read generated clip: %v", err)
	}
	return data
}

// assertMP4PlaysWithFaststart checks that the MP4 at mp4Path has an h264
// video stream and an aac audio stream (ffprobe), and that it is
// faststart — the moov atom appears before mdat in the file, which is what
// -movflags +faststart produces and what lets browsers start playback
// before the whole file downloads.
func assertMP4PlaysWithFaststart(t *testing.T, ffmpegPath, mp4Path string) {
	t.Helper()

	ffprobePath := strings.TrimSuffix(ffmpegPath, "ffmpeg") + "ffprobe"
	out, err := exec.Command(
		ffprobePath, "-v", "error",
		"-show_entries", "stream=codec_name,codec_type",
		"-of", "csv=p=0",
		mp4Path,
	).Output()
	if err != nil {
		t.Fatalf("ffprobe mp4: %v", err)
	}
	streams := string(out)
	if !strings.Contains(streams, "h264") {
		t.Errorf("expected an h264 video stream in mp4, got streams:\n%s", streams)
	}
	if !strings.Contains(streams, "aac") {
		t.Errorf("expected an aac audio stream in mp4, got streams:\n%s", streams)
	}

	data, err := os.ReadFile(mp4Path)
	if err != nil {
		t.Fatalf("read mp4: %v", err)
	}
	moovIdx := findAtom(data, "moov")
	mdatIdx := findAtom(data, "mdat")
	if moovIdx < 0 || mdatIdx < 0 {
		t.Fatalf("mp4 missing moov or mdat atom (moov=%d, mdat=%d)", moovIdx, mdatIdx)
	}
	if moovIdx > mdatIdx {
		t.Errorf("expected moov atom before mdat (faststart), got moov at %d, mdat at %d", moovIdx, mdatIdx)
	}
}

// findAtom returns the byte offset of an MP4 box's 4-char type tag (as it
// appears 4 bytes into the box, after the box's 4-byte size field), or -1.
func findAtom(data []byte, fourCC string) int {
	tag := []byte(fourCC)
	for i := 4; i+4 <= len(data); i++ {
		if string(data[i:i+4]) == string(tag) {
			return i - 4
		}
	}
	return -1
}

func TestEndToEnd_LocalMode_UploadTranscodeCallback(t *testing.T) { runEndToEnd(t, "public") }

func TestEndToEnd_LocalMode_UploadTranscodeCallbackPrivate(t *testing.T) { runEndToEnd(t, "private") }
