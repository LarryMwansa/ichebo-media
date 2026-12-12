package upload

import (
	"fmt"
	"sync"

	"github.com/ichebo/media/pkg/state"
)

const defaultChunkSize = 5 * 1024 * 1024 // 5 MB

type Session struct {
	ID            string
	RecordID      string
	TenantID      string
	Filename      string
	FileSizeBytes int64
	TotalChunks   int
	ChunkSize     int64
	TempDir       string
	Received      map[int]string // chunk index → sha256 checksum
	mu            sync.Mutex
}

func (s *Session) MarkReceived(n int, checksum string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Received[n] = checksum
}

func (s *Session) IsComplete() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Received) == s.TotalChunks
}

func (s *Session) ChecksumFor(n int) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.Received[n]
	return c, ok
}

// ToRow returns the persistable snapshot of this session, for state.DB.
func (s *Session) ToRow() state.UploadSessionRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	received := make(map[int]string, len(s.Received))
	for k, v := range s.Received {
		received[k] = v
	}
	return state.UploadSessionRow{
		ID: s.ID, RecordID: s.RecordID, TenantID: s.TenantID, Filename: s.Filename,
		FileSizeBytes: s.FileSizeBytes, ChunkSize: s.ChunkSize, TotalChunks: s.TotalChunks,
		TempDir: s.TempDir, Received: received,
	}
}

// Registry holds active upload sessions in memory.
type Registry struct {
	sessions map[string]*Session
	mu       sync.RWMutex
}

func NewRegistry() *Registry {
	return &Registry{sessions: make(map[string]*Session)}
}

func (r *Registry) Create(id, recordID, tenantID, filename string, fileSize, chunkSize int64) *Session {
	if chunkSize <= 0 {
		chunkSize = defaultChunkSize
	}
	totalChunks := int((fileSize + chunkSize - 1) / chunkSize)

	s := &Session{
		ID:            id,
		RecordID:      recordID,
		TenantID:      tenantID,
		Filename:      filename,
		FileSizeBytes: fileSize,
		TotalChunks:   totalChunks,
		ChunkSize:     chunkSize,
		Received:      make(map[int]string),
	}

	r.mu.Lock()
	r.sessions[id] = s
	r.mu.Unlock()
	return s
}

func (r *Registry) Get(id string) (*Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sessions[id]
	if !ok {
		return nil, fmt.Errorf("upload session %q not found", id)
	}
	return s, nil
}

func (r *Registry) Delete(id string) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}

// Restore reconstructs a Session from a persisted row (state.DB) exactly as
// it was — including already-received chunks — instead of recomputing
// TotalChunks from scratch, and inserts it into the registry. Used on boot
// to recover sessions that survived a restart.
func (r *Registry) Restore(row state.UploadSessionRow) *Session {
	received := make(map[int]string, len(row.Received))
	for k, v := range row.Received {
		received[k] = v
	}
	s := &Session{
		ID: row.ID, RecordID: row.RecordID, TenantID: row.TenantID, Filename: row.Filename,
		FileSizeBytes: row.FileSizeBytes, ChunkSize: row.ChunkSize, TotalChunks: row.TotalChunks,
		TempDir: row.TempDir, Received: received,
	}
	r.mu.Lock()
	r.sessions[s.ID] = s
	r.mu.Unlock()
	return s
}
