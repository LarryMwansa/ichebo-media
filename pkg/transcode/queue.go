package transcode

import (
	"fmt"
	"sync"
	"time"

	"github.com/ichebo/media/pkg/state"
)

const (
	StatusQueued     = "queued"
	StatusProcessing = "processing"
	StatusComplete   = "complete"
	StatusFailed     = "failed"
)

// Job represents a single transcode request.
type Job struct {
	ID           string
	UploadID     string
	RecordID     string
	TenantID     string
	Title        string
	RawObjectKey string
	Profiles     []string
	Status       string
	ProgressPct  int
	Error        string
	CreatedAt    time.Time
	CompletedAt  *time.Time
	Visibility   string // "public" (default) or "private" (MP4 only, signed delivery)

	// Output — set once the job completes. Mirrors what the webhook payload
	// carries, so a status poll can fully reconcile a record even if the
	// webhook delivery itself was lost (e.g. Django was briefly unreachable).
	VideoURL        string
	ThumbnailURL    string
	MP4URL          string
	DurationSeconds int

	mu sync.Mutex
}

func (j *Job) SetStatus(status string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Status = status
	if status == StatusComplete || status == StatusFailed {
		now := time.Now()
		j.CompletedAt = &now
	}
}

func (j *Job) SetProgress(pct int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ProgressPct = pct
}

func (j *Job) SetError(err string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Error = err
}

// SetOutput records the transcode result so a later status poll can recover
// it even if the push webhook to Django never arrived. mp4URL is empty when
// the MP4 rendition failed — that failure does not fail the whole job.
func (j *Job) SetOutput(videoURL, thumbnailURL, mp4URL string, durationSeconds int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.VideoURL = videoURL
	j.ThumbnailURL = thumbnailURL
	j.MP4URL = mp4URL
	j.DurationSeconds = durationSeconds
}

// ToRow returns the persistable snapshot of this job, for state.DB.
func (j *Job) ToRow() state.JobRow {
	j.mu.Lock()
	defer j.mu.Unlock()
	profiles := make([]string, len(j.Profiles))
	copy(profiles, j.Profiles)
	return state.JobRow{
		ID: j.ID, UploadID: j.UploadID, RecordID: j.RecordID, TenantID: j.TenantID, Title: j.Title,
		RawObjectKey: j.RawObjectKey, Profiles: profiles, Status: j.Status, ProgressPct: j.ProgressPct,
		Error: j.Error, CreatedAt: j.CreatedAt, CompletedAt: j.CompletedAt,
		VideoURL: j.VideoURL, ThumbnailURL: j.ThumbnailURL, MP4URL: j.MP4URL, DurationSeconds: j.DurationSeconds,
		Visibility: j.Visibility,
	}
}

// JobFromRow reconstructs a Job from a persisted row exactly as it was.
func JobFromRow(row state.JobRow) *Job {
	profiles := make([]string, len(row.Profiles))
	copy(profiles, row.Profiles)
	return &Job{
		ID: row.ID, UploadID: row.UploadID, RecordID: row.RecordID, TenantID: row.TenantID, Title: row.Title,
		RawObjectKey: row.RawObjectKey, Profiles: profiles, Status: row.Status, ProgressPct: row.ProgressPct,
		Error: row.Error, CreatedAt: row.CreatedAt, CompletedAt: row.CompletedAt,
		VideoURL: row.VideoURL, ThumbnailURL: row.ThumbnailURL, MP4URL: row.MP4URL, DurationSeconds: row.DurationSeconds,
		Visibility: row.Visibility,
	}
}

func (j *Job) Snapshot() JobSnapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	return JobSnapshot{
		ID:              j.ID,
		Status:          j.Status,
		ProgressPct:     j.ProgressPct,
		Error:           j.Error,
		VideoURL:        j.VideoURL,
		ThumbnailURL:    j.ThumbnailURL,
		MP4URL:          j.MP4URL,
		DurationSeconds: j.DurationSeconds,
	}
}

type JobSnapshot struct {
	ID              string `json:"job_id"`
	Status          string `json:"status"`
	ProgressPct     int    `json:"progress_pct"`
	Error           string `json:"error,omitempty"`
	VideoURL        string `json:"video_url,omitempty"`
	ThumbnailURL    string `json:"thumbnail_url,omitempty"`
	MP4URL          string `json:"mp4_url,omitempty"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
}

// Queue manages the in-memory job list and dispatch channel.
type Queue struct {
	jobs map[string]*Job
	ch   chan *Job
	mu   sync.RWMutex
}

func NewQueue(bufferSize int) *Queue {
	return &Queue{
		jobs: make(map[string]*Job),
		ch:   make(chan *Job, bufferSize),
	}
}

func (q *Queue) Enqueue(job *Job) error {
	q.mu.Lock()
	q.jobs[job.ID] = job
	q.mu.Unlock()

	select {
	case q.ch <- job:
		return nil
	default:
		return fmt.Errorf("queue full — try again later")
	}
}

// Load records a job for status lookups (GET /engine/transcode/{id}/status)
// without dispatching it to a worker — for a terminal (complete/failed) job
// restored from state.DB on boot, where re-running it would be wrong.
func (q *Queue) Load(job *Job) {
	q.mu.Lock()
	q.jobs[job.ID] = job
	q.mu.Unlock()
}

func (q *Queue) Get(id string) (*Job, error) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	j, ok := q.jobs[id]
	if !ok {
		return nil, fmt.Errorf("job %q not found", id)
	}
	return j, nil
}

// Chan returns the receive-only channel for workers to pull jobs from.
func (q *Queue) Chan() <-chan *Job {
	return q.ch
}

// FailedSince counts jobs that failed (CompletedAt set, Status failed) at or
// after the given time.
func (q *Queue) FailedSince(since time.Time) int {
	q.mu.RLock()
	defer q.mu.RUnlock()
	count := 0
	for _, j := range q.jobs {
		j.mu.Lock()
		if j.Status == StatusFailed && j.CompletedAt != nil && !j.CompletedAt.Before(since) {
			count++
		}
		j.mu.Unlock()
	}
	return count
}
