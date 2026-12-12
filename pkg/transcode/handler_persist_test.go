package transcode

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ichebo/media/pkg/state"
)

func TestHandler_StartTranscode_PersistsJob(t *testing.T) {
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	h := NewHandler(NewQueue(10), db)

	body, _ := json.Marshal(TranscodeRequest{RecordID: "rec1", RawObjectKey: "uploads/rec1/original.mp4"})
	req := httptest.NewRequest(http.MethodPost, "/engine/transcode", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.StartTranscode(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}

	rows, err := db.LoadJobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].RecordID != "rec1" || rows[0].Status != StatusQueued {
		t.Fatalf("unexpected persisted job(s): %+v", rows)
	}
}

func TestQueue_Load_DoesNotDispatchToChannel(t *testing.T) {
	q := NewQueue(10)
	job := &Job{ID: "j1", Status: StatusComplete}
	q.Load(job)

	got, err := q.Get("j1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "j1" {
		t.Fatalf("unexpected job: %+v", got)
	}
	select {
	case <-q.Chan():
		t.Fatal("Load must not push the job onto the dispatch channel")
	default:
	}
}

func TestJob_ToRow_JobFromRow_RoundTrip(t *testing.T) {
	job := &Job{
		ID: "j1", UploadID: "u1", RecordID: "r1", TenantID: "t1", Title: "x",
		RawObjectKey: "uploads/r1/original.mp4", Profiles: []string{"720p"},
		Status: StatusProcessing, ProgressPct: 50,
	}
	row := job.ToRow()
	restored := JobFromRow(row)

	if restored.ID != job.ID || restored.RecordID != job.RecordID || restored.Status != job.Status {
		t.Fatalf("round-trip mismatch: %+v vs %+v", job, restored)
	}
	if len(restored.Profiles) != 1 || restored.Profiles[0] != "720p" {
		t.Fatalf("unexpected profiles after round-trip: %+v", restored.Profiles)
	}
}
