package main

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ichebo/media/pkg/config"
	"github.com/ichebo/media/pkg/health"
	"github.com/ichebo/media/pkg/state"
	"github.com/ichebo/media/pkg/storage"
	"github.com/ichebo/media/pkg/stream"
	"github.com/ichebo/media/pkg/transcode"
	"github.com/ichebo/media/pkg/upload"
	"github.com/ichebo/media/pkg/uploadportal"
	"github.com/ichebo/media/pkg/webhook"
)

// withCORS wraps a handler with CORS headers scoped to an allowed-origin
// list, plus OPTIONS preflight handling. Only applied to the upload and
// upload-portal routes — those are the only ones called directly from a
// browser; every other /engine/ route is called server-to-server (Django's
// webhook handlers, MediaMTX's hooks), which never needs CORS because the
// browser is never the caller.
//
// An Origin that is not in the allow-list gets no Access-Control-Allow-Origin
// header at all — previously this fell back to the first configured origin,
// which would have made every other origin's preflight look "allowed" even
// though the browser enforces the mismatch on the real response anyway. No
// fallback keeps the header's meaning honest.
func withCORS(allowedOriginsStr string, next http.HandlerFunc) http.HandlerFunc {
	origins := strings.Split(allowedOriginsStr, ",")
	for i := range origins {
		origins[i] = strings.TrimSpace(origins[i])
	}

	return func(w http.ResponseWriter, r *http.Request) {
		reqOrigin := r.Header.Get("Origin")
		for _, o := range origins {
			if o != "" && o == reqOrigin {
				w.Header().Set("Access-Control-Allow-Origin", o)
				break
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Chunk-Checksum, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

// requireAPIKey wraps a handler so it 401s unless the caller presents
// "Authorization: Bearer <key>", compared in constant time. Applied to every
// /engine/* route except /health and the browser-facing chunk PUT (which
// cannot carry the key — see ReceiveChunk's registration in main for why an
// unguessable upload_id, itself only ever issued behind this same check, is
// that route's authorisation instead).
func requireAPIKey(key string, next http.HandlerFunc) http.HandlerFunc {
	expected := "Bearer " + key
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// restoreState reloads upload sessions and transcode jobs from stateDB on
// boot. A job already StatusComplete or StatusFailed is loaded only for
// status lookups; one left StatusQueued or StatusProcessing is reset to
// StatusQueued and re-enqueued, since whatever worker goroutine might have
// been handling it no longer exists.
func restoreState(stateDB *state.DB, registry *upload.Registry, queue *transcode.Queue) {
	sessions, err := stateDB.LoadUploadSessions()
	if err != nil {
		log.Printf("[mediad] load upload sessions: %v", err)
	}
	for _, row := range sessions {
		registry.Restore(row)
	}
	if len(sessions) > 0 {
		log.Printf("[mediad] restored %d upload session(s)", len(sessions))
	}

	jobs, err := stateDB.LoadJobs()
	if err != nil {
		log.Printf("[mediad] load transcode jobs: %v", err)
	}
	requeued := 0
	for _, row := range jobs {
		job := transcode.JobFromRow(row)
		if job.Status == transcode.StatusQueued || job.Status == transcode.StatusProcessing {
			job.SetStatus(transcode.StatusQueued)
			if err := queue.Enqueue(job); err != nil {
				log.Printf("[mediad] re-queue job %s: %v", job.ID, err)
				continue
			}
			requeued++
		} else {
			queue.Load(job)
		}
	}
	if len(jobs) > 0 {
		log.Printf("[mediad] restored %d transcode job(s), %d re-queued", len(jobs), requeued)
	}
}

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("[mediad] config error: %v", err)
	}

	// ── Storage ──────────────────────────────────────────────────────────────
	var uploadStore storage.UploadStore
	var deliveryStore storage.DeliveryStore

	if cfg.LocalMode {
		log.Println("[mediad] local mode — using disk storage at", cfg.TempDir)
		uploadLocal, err := storage.NewLocalStore(cfg.TempDir + "/upload")
		if err != nil {
			log.Fatalf("init upload store: %v", err)
		}
		deliveryLocal, err := storage.NewLocalStore(cfg.TempDir + "/delivery")
		if err != nil {
			log.Fatalf("init delivery store: %v", err)
		}
		uploadStore = uploadLocal
		deliveryStore = deliveryLocal
	} else {
		log.Println("[mediad] production mode — S3 storage at", cfg.S3Endpoint)
		uploadS3, err := storage.NewS3Store(storage.S3Config{
			Endpoint:   cfg.S3Endpoint,
			Region:     cfg.S3Region,
			AccessKey:  cfg.S3AccessKey,
			SecretKey:  cfg.S3SecretKey,
			Bucket:     cfg.UploadBucket,
			CDNBaseURL: "",
		})
		if err != nil {
			log.Fatalf("init upload S3 store: %v", err)
		}
		deliveryS3, err := storage.NewS3Store(storage.S3Config{
			Endpoint:   cfg.S3Endpoint,
			Region:     cfg.S3Region,
			AccessKey:  cfg.S3AccessKey,
			SecretKey:  cfg.S3SecretKey,
			Bucket:     cfg.DeliveryBucket,
			CDNBaseURL: cfg.CDNBaseURL,
		})
		if err != nil {
			log.Fatalf("init delivery S3 store: %v", err)
		}
		uploadStore = uploadS3
		deliveryStore = deliveryS3
	}

	// ── Webhook client ───────────────────────────────────────────────────────
	var webhookClient *webhook.Client
	if cfg.DjangoWebhookURL != "" {
		webhookClient = webhook.NewClient(cfg.DjangoWebhookURL, cfg.DjangoAPIKey, cfg.DjangoCallbackPath)
	}

	// ── Persisted state — upload sessions and transcode jobs survive a
	// restart (deploy, crash, OOM) instead of vanishing from memory. ────────
	stateDB, err := state.Open(cfg.StateDBPath)
	if err != nil {
		log.Fatalf("[mediad] state db: %v", err)
	}
	defer stateDB.Close()

	// ── Stream session registry + archiver ──────────────────────────────────
	streamRegistry := stream.NewRegistry()
	streamArchiver := stream.NewArchiver(deliveryStore, cfg.FFmpegPath, cfg.TempDir, webhookClient)
	streamHandler := stream.NewHandler(streamRegistry, streamArchiver, webhookClient)

	// ── Upload registry ──────────────────────────────────────────────────────
	registry := upload.NewRegistry()
	uploadHandler := upload.NewHandler(registry, uploadStore, cfg.TempDir, stateDB)

	// ── Transcode queue + worker pool ────────────────────────────────────────
	queue := transcode.NewQueue(100)
	pool := transcode.NewWorkerPool(
		cfg.WorkerCount,
		queue,
		uploadStore,
		deliveryStore,
		cfg.FFmpegPath,
		cfg.TempDir,
		webhookClient,
		cfg.LocalMode,
		stateDB,
	)
	pool.SetPrivateBaseURL(cfg.PrivateBaseURL)

	// Restore upload sessions and transcode jobs persisted before a prior
	// restart. Jobs left queued/processing are re-queued (reset to queued —
	// nothing is still actively "processing" them after a restart); complete
	// and failed jobs are loaded for status lookups only, not re-run.
	restoreState(stateDB, registry, queue)

	pool.Start()
	log.Printf("[mediad] started %d transcode workers", cfg.WorkerCount)

	transcodeHandler := transcode.NewHandler(queue, stateDB)

	// ── Upload portal ─────────────────────────────────────────────────────────
	portalHandler := uploadportal.NewHandler(uploadportal.Config{
		APIKey:         cfg.DjangoAPIKey,
		DjangoCallback: cfg.DjangoWebhookURL,
	})

	// ── HTTP routes ──────────────────────────────────────────────────────────
	mux := http.NewServeMux()

	mux.HandleFunc("/health", health.Handler)
	storageMode := "s3"
	if cfg.LocalMode {
		storageMode = "local"
	}
	mux.HandleFunc("/engine/status", requireAPIKey(cfg.DjangoAPIKey, transcode.EngineStatusHandler(queue, cfg.WorkerCount, config.FFmpegAvailable(cfg.FFmpegPath), storageMode)))

	// Upload portal — the browser-facing upload page served at /upload.
	// Not wrapped in requireAPIKey: a browser navigation to this page cannot
	// carry an Authorization header at all. It is already authorised by its
	// own signed, expiring token in the query string (VerifyToken), issued
	// by Django's session-authenticated UploadPortalTokenView.
	mux.HandleFunc("/upload", withCORS(cfg.CORSAllowedOrigin, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		portalHandler.ServeUploadPage(w, r)
	}))

	// Upload routes — wrapped in withCORS since these are called directly
	// from the browser (see withCORS's doc comment for why the other
	// /engine/ routes below are not).
	//
	// init and complete require the shared key like every other /engine/*
	// route. The chunk PUT cannot carry it — a browser never has the server
	// secret — so it is authorised instead by the upload_id itself: that ID
	// is an unguessable UUID (crypto/rand via google/uuid) that only ever
	// comes into existence from a successful, key-authenticated call to
	// /engine/upload/init, and ReceiveChunk 404s on any ID it does not
	// recognise (upload.Handler.ReceiveChunk via Registry.Get).
	mux.HandleFunc("/engine/upload/init", withCORS(cfg.CORSAllowedOrigin, requireAPIKey(cfg.DjangoAPIKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		uploadHandler.InitUpload(w, r)
	})))
	mux.HandleFunc("/engine/upload/", withCORS(cfg.CORSAllowedOrigin, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			uploadHandler.ReceiveChunk(w, r)
		case http.MethodPost:
			requireAPIKey(cfg.DjangoAPIKey, uploadHandler.CompleteUpload)(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))

	// Stream routes
	mux.HandleFunc("/engine/stream/start", requireAPIKey(cfg.DjangoAPIKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		streamHandler.Start(w, r)
	}))
	mux.HandleFunc("/engine/stream/end", requireAPIKey(cfg.DjangoAPIKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		streamHandler.End(w, r)
	}))
	mux.HandleFunc("/engine/stream/active", requireAPIKey(cfg.DjangoAPIKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		streamHandler.Active(w, r)
	}))

	// Transcode routes
	mux.HandleFunc("/engine/transcode", requireAPIKey(cfg.DjangoAPIKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		transcodeHandler.StartTranscode(w, r)
	}))
	mux.HandleFunc("/engine/transcode/", requireAPIKey(cfg.DjangoAPIKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		transcodeHandler.JobStatus(w, r)
	}))

	// ── Server ───────────────────────────────────────────────────────────────
	srv := &http.Server{
		Addr:    ":" + cfg.Port,
		Handler: mux,
	}

	go func() {
		log.Printf("[mediad] listening on :%s", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	// Graceful shutdown — drain in-flight transcodes up to 10 minutes.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	<-quit

	log.Println("[mediad] shutting down — waiting for in-flight transcodes (max 10 min)...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("[mediad] shutdown error: %v", err)
	}
	log.Println("[mediad] stopped")
}
