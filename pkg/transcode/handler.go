package transcode

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ichebo/media/pkg/state"
)

type Handler struct {
	queue *Queue
	store *state.DB // optional: nil disables persistence (e.g. in tests)
}

func NewHandler(queue *Queue, store *state.DB) *Handler {
	return &Handler{queue: queue, store: store}
}

type TranscodeRequest struct {
	UploadID        string   `json:"upload_id"`
	RecordID        string   `json:"record_id"`
	RawObjectKey    string   `json:"raw_object_key"`
	TenantID        string   `json:"tenant_id"`
	Title           string   `json:"title"`
	QualityProfiles []string `json:"quality_profiles"`
	// Visibility is "public" (default: HLS + MP4, open addresses) or "private"
	// (MP4 + thumbnail only, delivered through signed, expiring addresses).
	Visibility string `json:"visibility"`
}

type TranscodeResponse struct {
	JobID string `json:"job_id"`
}

func (h *Handler) StartTranscode(w http.ResponseWriter, r *http.Request) {
	var req TranscodeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.RecordID == "" || req.RawObjectKey == "" {
		http.Error(w, "record_id and raw_object_key are required", http.StatusBadRequest)
		return
	}

	if req.Visibility == "" {
		req.Visibility = "public"
	}
	if req.Visibility != "public" && req.Visibility != "private" {
		http.Error(w, `visibility must be "public" or "private"`, http.StatusBadRequest)
		return
	}

	job := &Job{
		Visibility:   req.Visibility,
		ID:           uuid.New().String(),
		UploadID:     req.UploadID,
		RecordID:     req.RecordID,
		TenantID:     req.TenantID,
		Title:        req.Title,
		RawObjectKey: req.RawObjectKey,
		Profiles:     req.QualityProfiles,
		Status:       StatusQueued,
		CreatedAt:    time.Now(),
	}

	if err := h.queue.Enqueue(job); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	h.persist(job)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(TranscodeResponse{JobID: job.ID})
}

func (h *Handler) persist(job *Job) {
	if h.store == nil {
		return
	}
	if err := h.store.SaveJob(job.ToRow()); err != nil {
		log.Printf("[transcode] persist job %s failed: %v", job.ID, err)
	}
}

func (h *Handler) JobStatus(w http.ResponseWriter, r *http.Request) {
	// URL: GET /engine/transcode/{job_id}/status
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/engine/transcode/"), "/")
	if len(parts) < 2 || parts[1] != "status" {
		http.Error(w, "invalid URL", http.StatusBadRequest)
		return
	}
	jobID := parts[0]

	job, err := h.queue.Get(jobID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(job.Snapshot())
}

type StatusResponse struct {
	QueueDepth      int    `json:"queue_depth"`
	ActiveWorkers   int    `json:"active_workers"`
	FFmpegAvailable bool   `json:"ffmpeg_available"`
	StorageMode     string `json:"storage_mode"`
	FailedJobsLast  int    `json:"failed_jobs_last_24h"`
}

// EngineStatusHandler reports queue depth, worker count, ffmpeg availability,
// the configured storage mode ("local" or "s3") and the number of jobs that
// failed in the last 24 hours. No secrets are included in the response.
func EngineStatusHandler(queue *Queue, workerCount int, ffmpegAvailable bool, storageMode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(StatusResponse{
			QueueDepth:      len(queue.ch),
			ActiveWorkers:   workerCount,
			FFmpegAvailable: ffmpegAvailable,
			StorageMode:     storageMode,
			FailedJobsLast:  queue.FailedSince(time.Now().Add(-24 * time.Hour)),
		})
	}
}
