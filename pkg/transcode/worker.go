package transcode

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ichebo/media/pkg/hls"
	"github.com/ichebo/media/pkg/state"
	"github.com/ichebo/media/pkg/storage"
	"github.com/ichebo/media/pkg/webhook"
)

// s3Downloader is satisfied by *storage.S3Store, enabling direct GetObject
// without a round-trip through a presigned URL.
type s3Downloader interface {
	DownloadToWriter(ctx context.Context, key string, w io.Writer) error
}

// deliveryCacheControl is applied to every object uploaded to the delivery
// store (HLS manifests/segments, thumbnails, the plain MP4 rendition) —
// these are content-addressed by record ID and never mutated in place.
const deliveryCacheControl = "public, max-age=31536000, immutable"

// WorkerPool runs workerCount goroutines pulling jobs from q.
type WorkerPool struct {
	count         int
	queue         *Queue
	uploadStore   storage.UploadStore
	deliveryStore storage.DeliveryStore
	ffmpegPath    string
	tempDir       string
	webhookCli    *webhook.Client
	localMode     bool      // true: a missing ffmpeg stubs the output. false: it fails the job.
	store         *state.DB // optional: nil disables persistence (e.g. in tests)
	privateBase   string    // public base address of the signed-delivery location, e.g. https://video.example/p
}

// SetPrivateBaseURL enables private (members-only) jobs. Without it a private
// job fails with a clear message rather than being published openly.
func (wp *WorkerPool) SetPrivateBaseURL(base string) {
	wp.privateBase = strings.TrimRight(base, "/")
}

// privateURL turns a private/ delivery key into the unsigned address the app signs.
func (wp *WorkerPool) privateURL(key string) string {
	return wp.privateBase + "/" + strings.TrimPrefix(key, storage.PrivatePrefix)
}

func NewWorkerPool(
	count int,
	queue *Queue,
	uploadStore storage.UploadStore,
	deliveryStore storage.DeliveryStore,
	ffmpegPath string,
	tempDir string,
	webhookCli *webhook.Client,
	localMode bool,
	store *state.DB,
) *WorkerPool {
	return &WorkerPool{
		count:         count,
		queue:         queue,
		uploadStore:   uploadStore,
		deliveryStore: deliveryStore,
		ffmpegPath:    ffmpegPath,
		tempDir:       tempDir,
		webhookCli:    webhookCli,
		localMode:     localMode,
		store:         store,
	}
}

func (wp *WorkerPool) persist(job *Job) {
	if wp.store == nil {
		return
	}
	if err := wp.store.SaveJob(job.ToRow()); err != nil {
		log.Printf("[transcode] persist job %s failed: %v", job.ID, err)
	}
}

func (wp *WorkerPool) Start() {
	for i := 0; i < wp.count; i++ {
		go wp.runWorker(i)
	}
}

func (wp *WorkerPool) runWorker(id int) {
	for job := range wp.queue.Chan() {
		log.Printf("[worker %d] starting job %s (record %s)", id, job.ID, job.RecordID)
		if err := wp.process(job); err != nil {
			log.Printf("[worker %d] job %s failed: %v", id, job.ID, err)
			job.SetError(err.Error())
			job.SetStatus(StatusFailed)
			wp.persist(job)
			wp.notifyDjango(job, "", "", "", 0)
		}
	}
}

func (wp *WorkerPool) process(job *Job) error {
	job.SetStatus(StatusProcessing)
	wp.persist(job)

	// Check FFmpeg availability. In local dev mode only, stub out the
	// transcode — config.Validate() already refuses to start the server
	// outside local mode if ffmpeg is missing, so this branch should be
	// unreachable there; treated as a hard failure anyway rather than
	// emitting the fake file:// stub URL to a real Django instance.
	if !wp.isFFmpegAvailable() {
		if !wp.localMode {
			return fmt.Errorf("ffmpeg not available at %q outside local mode", wp.ffmpegPath)
		}
		log.Printf("[transcode] ffmpeg not available — stub mode for job %s", job.ID)
		job.SetProgress(100)
		job.SetStatus(StatusComplete)
		stubURL := "file:///tmp/ichebo-media/stub-video.m3u8"
		job.SetOutput(stubURL, "", "", 0)
		wp.persist(job)
		wp.notifyDjango(job, stubURL, "", "", 0)
		return nil
	}

	workDir := filepath.Join(wp.tempDir, "transcode", job.ID)
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return fmt.Errorf("create work dir: %w", err)
	}
	defer os.RemoveAll(workDir)

	// Download raw file from upload store.
	inputPath := filepath.Join(workDir, "input"+filepath.Ext(job.RawObjectKey))
	if err := wp.downloadFromStore(job.RawObjectKey, inputPath); err != nil {
		return fmt.Errorf("download raw file: %w", err)
	}

	if job.Visibility == "private" {
		return wp.processPrivate(job, workDir, inputPath)
	}

	// Determine which profiles to run.
	profiles := resolveProfiles(job.Profiles)

	// Probe duration so we can report it to Django on completion.
	durationSeconds := wp.probeDuration(inputPath)

	// Transcode each profile — emit per-profile progress using the probed duration.
	for i, profile := range profiles {
		baseProgress := (i * 80) / len(profiles)
		profileProgress := 80 / len(profiles)
		job.SetProgress(baseProgress)

		outDir := filepath.Join(workDir, profile.Name)
		if err := os.MkdirAll(outDir, 0755); err != nil {
			return fmt.Errorf("create output dir for %s: %w", profile.Name, err)
		}
		if err := wp.transcodeProfileWithProgress(inputPath, outDir, profile, durationSeconds, func(pct int) {
			job.SetProgress(baseProgress + (pct*profileProgress)/100)
		}); err != nil {
			return fmt.Errorf("transcode %s: %w", profile.Name, err)
		}
		// Upload segments and manifest.
		if err := wp.uploadProfileOutput(job.RecordID, profile.Name, outDir); err != nil {
			return fmt.Errorf("upload %s output: %w", profile.Name, err)
		}
	}

	job.SetProgress(85)

	// Extract and upload thumbnail. Non-fatal: thumbKey stays empty on any
	// failure, and thumbURL is only ever set from a key that was actually
	// stored (see below).
	thumbKey := ""
	thumbPath := filepath.Join(workDir, "thumbnail.jpg")
	if err := wp.extractThumbnail(inputPath, thumbPath, durationSeconds); err != nil {
		log.Printf("[transcode] thumbnail extraction failed for job %s: %v", job.ID, err)
	} else if f, err := os.Open(thumbPath); err != nil {
		log.Printf("[transcode] thumbnail open failed for job %s: %v", job.ID, err)
	} else {
		fi, _ := f.Stat()
		key := fmt.Sprintf("videos/%s/thumbnail.jpg", job.RecordID)
		if err := wp.deliveryStore.PutObject(context.Background(), key, f, fi.Size(), storage.ContentTypeForKey(key), deliveryCacheControl); err != nil {
			log.Printf("[transcode] thumbnail upload failed for job %s: %v", job.ID, err)
		} else {
			thumbKey = key
		}
		f.Close()
	}

	// Produce and upload a plain MP4 rendition — every browser plays MP4
	// natively, unlike HLS, which needs hls.js and can be fragile. Non-fatal:
	// mp4Key stays empty (and mp4_url is omitted from the callback) on failure.
	mp4Key := ""
	mp4Path := filepath.Join(workDir, "video.mp4")
	if err := wp.transcodeMP4(inputPath, mp4Path, wp.hasVideoStream(inputPath)); err != nil {
		log.Printf("[transcode] mp4 rendition failed for job %s: %v", job.ID, err)
	} else if f, err := os.Open(mp4Path); err != nil {
		log.Printf("[transcode] mp4 open failed for job %s: %v", job.ID, err)
	} else {
		fi, _ := f.Stat()
		key := fmt.Sprintf("videos/%s/video.mp4", job.RecordID)
		if err := wp.deliveryStore.PutObject(context.Background(), key, f, fi.Size(), storage.ContentTypeForKey(key), deliveryCacheControl); err != nil {
			log.Printf("[transcode] mp4 upload failed for job %s: %v", job.ID, err)
		} else {
			mp4Key = key
		}
		f.Close()
	}

	// Build and upload master manifest.
	hlsProfiles := make([]hls.Profile, len(profiles))
	for i, p := range profiles {
		bw := 4_000_000
		switch p.Name {
		case "720p":
			bw = 2_000_000
		case "480p":
			bw = 1_000_000
		case "360p":
			bw = 600_000
		case "audio":
			bw = 128_000
		}
		hlsProfiles[i] = hls.Profile{Name: p.Name, Width: p.Width, Height: p.Height, Bandwidth: bw}
	}
	masterManifest := hls.BuildMasterManifest(hlsProfiles)
	masterKey := fmt.Sprintf("videos/%s/index.m3u8", job.RecordID)
	if err := wp.deliveryStore.PutObject(
		context.Background(), masterKey,
		strings.NewReader(masterManifest), int64(len(masterManifest)),
		storage.ContentTypeForKey(masterKey), deliveryCacheControl,
	); err != nil {
		return fmt.Errorf("upload master manifest: %w", err)
	}

	job.SetProgress(100)
	job.SetStatus(StatusComplete)

	videoURL := wp.deliveryStore.GetPublicURL(masterKey)
	thumbURL := ""
	if thumbKey != "" {
		thumbURL = wp.deliveryStore.GetPublicURL(thumbKey)
	}
	mp4URL := ""
	if mp4Key != "" {
		mp4URL = wp.deliveryStore.GetPublicURL(mp4Key)
	}
	job.SetOutput(videoURL, thumbURL, mp4URL, durationSeconds)
	wp.persist(job)
	wp.notifyDjango(job, videoURL, thumbURL, mp4URL, durationSeconds)

	return nil
}

// transcodeProfileWithProgress runs FFmpeg for one quality profile and calls
// onProgress(0-100) as FFmpeg reports time= on stderr.
// totalSeconds==0 disables percentage reporting (onProgress is still called at 0 and 100).
func (wp *WorkerPool) transcodeProfileWithProgress(
	inputPath, outDir string,
	profile QualityProfile,
	totalSeconds int,
	onProgress func(int),
) error {
	segPattern := filepath.Join(outDir, "segment_%03d.ts")
	manifestPath := filepath.Join(outDir, "index.m3u8")

	args := []string{"-i", inputPath, "-y", "-progress", "pipe:2", "-nostats"}
	args = append(args, profile.FFmpegVideoArgs()...)
	args = append(args,
		"-hls_time", "6",
		"-hls_list_size", "0",
		"-hls_segment_filename", segPattern,
		manifestPath,
	)

	cmd := exec.Command(wp.ffmpegPath, args...)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg start: %w", err)
	}

	onProgress(0)
	for pct := range parseFFmpegProgress(stderrPipe, totalSeconds) {
		onProgress(pct)
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("ffmpeg: %w", err)
	}
	onProgress(100)
	return nil
}

// transcodeProfile is the simple non-progress variant kept for callers that
// do not need per-profile progress updates (e.g. tests).
func (wp *WorkerPool) transcodeProfile(inputPath, outDir string, profile QualityProfile) error {
	return wp.transcodeProfileWithProgress(inputPath, outDir, profile, 0, func(int) {})
}

// probeDuration runs ffprobe to get the duration of the input file in seconds.
// Returns 0 on any error — callers treat 0 as "duration unknown".
func (wp *WorkerPool) probeDuration(inputPath string) int {
	out, err := exec.Command(
		"ffprobe",
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		inputPath,
	).Output()
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(string(out))
	// duration may be "123.456000"
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		s = s[:dot]
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// extractThumbnail grabs a single frame as a JPEG. It seeks to
// min(1s, duration/2) first — seeking to a fixed 10s past a short clip's end
// produces an empty file — and falls back to the very first frame if that
// attempt fails or yields nothing.
func (wp *WorkerPool) extractThumbnail(inputPath, thumbPath string, durationSeconds int) error {
	seek := 0.0
	if durationSeconds > 0 {
		seek = float64(durationSeconds) / 2
		if seek > 1 {
			seek = 1
		}
	}
	if err := wp.runThumbnailExtract(inputPath, thumbPath, seek); err == nil && fileNonEmpty(thumbPath) {
		return nil
	}
	if err := wp.runThumbnailExtract(inputPath, thumbPath, 0); err != nil {
		return fmt.Errorf("ffmpeg thumbnail: %w", err)
	}
	if !fileNonEmpty(thumbPath) {
		return fmt.Errorf("ffmpeg thumbnail: produced an empty file")
	}
	return nil
}

func (wp *WorkerPool) runThumbnailExtract(inputPath, thumbPath string, seekSeconds float64) error {
	cmd := exec.Command(wp.ffmpegPath,
		"-ss", fmt.Sprintf("%.3f", seekSeconds),
		"-i", inputPath,
		"-frames:v", "1",
		"-y", thumbPath,
	)
	return cmd.Run()
}

func fileNonEmpty(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Size() > 0
}

// hasVideoStream reports whether inputPath has at least one video stream
// (false for audio-only sources, e.g. a podcast upload).
func (wp *WorkerPool) hasVideoStream(inputPath string) bool {
	out, err := exec.Command(
		"ffprobe", "-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_type",
		"-of", "csv=p=0",
		inputPath,
	).Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
}

// transcodeMP4 produces a single plain MP4 rendition from the original
// input, for browsers where HLS playback is unreliable: H.264 (yuv420p,
// profile high) + AAC, capped at 1280x720 without upscaling, CRF ~23, with
// -movflags +faststart so the moov atom is written before mdat. Audio-only
// sources (hasVideo==false) get AAC audio only, no video stream.
func (wp *WorkerPool) transcodeMP4(inputPath, outPath string, hasVideo bool) error {
	var args []string
	if hasVideo {
		args = []string{
			"-i", inputPath, "-y",
			"-vf", "scale='min(1280,iw)':'min(720,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
			"-c:v", "libx264", "-profile:v", "high", "-pix_fmt", "yuv420p", "-crf", "23",
			"-c:a", "aac",
			"-movflags", "+faststart",
			outPath,
		}
	} else {
		args = []string{
			"-i", inputPath, "-y",
			"-vn",
			"-c:a", "aac",
			outPath,
		}
	}
	cmd := exec.Command(wp.ffmpegPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := string(out)
		if len(tail) > 2000 {
			tail = tail[len(tail)-2000:]
		}
		return fmt.Errorf("ffmpeg mp4: %w: %s", err, tail)
	}
	return nil
}

func (wp *WorkerPool) uploadProfileOutput(recordID, profileName, outDir string) error {
	return filepath.Walk(outDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(outDir, path)
		key := fmt.Sprintf("videos/%s/%s/%s", recordID, profileName, rel)
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		fi, _ := f.Stat()
		return wp.deliveryStore.PutObject(context.Background(), key, f, fi.Size(), storage.ContentTypeForKey(key), deliveryCacheControl)
	})
}

func (wp *WorkerPool) downloadFromStore(key, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return err
	}

	// S3Store implements s3Downloader — use direct GetObject (no presigned round-trip).
	if dl, ok := wp.uploadStore.(s3Downloader); ok {
		f, err := os.Create(destPath)
		if err != nil {
			return err
		}
		defer f.Close()
		return dl.DownloadToWriter(context.Background(), key, f)
	}

	// LocalStore: GetPresignedURL returns a file:// URI — copy the file directly.
	url, err := wp.uploadStore.GetPresignedURL(context.Background(), key, time.Hour)
	if err != nil {
		return err
	}
	if strings.HasPrefix(url, "file://") {
		return copyFile(strings.TrimPrefix(url, "file://"), destPath)
	}

	// Generic fallback: HTTP download of a presigned URL.
	f, err := os.Create(destPath)
	if err != nil {
		return err
	}
	defer f.Close()
	return storage.HTTPDownload(url, f)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func (wp *WorkerPool) isFFmpegAvailable() bool {
	cmd := exec.Command(wp.ffmpegPath, "-version")
	return cmd.Run() == nil
}

func (wp *WorkerPool) notifyDjango(job *Job, videoURL, thumbURL, mp4URL string, duration int) {
	if wp.webhookCli == nil {
		return
	}
	payload := webhook.TranscodeCompletePayload{
		JobID:           job.ID,
		RecordID:        job.RecordID,
		TenantID:        job.TenantID,
		Title:           job.Title,
		Status:          job.Status,
		VideoURL:        videoURL,
		ThumbnailURL:    thumbURL,
		MP4URL:          mp4URL,
		DurationSeconds: duration,
		// Empty slice, not nil: Django expects JSON [] here, not null, even
		// though mediad does not yet report per-quality variant URLs.
		QualityVariants: []webhook.QualityVariant{},
		Visibility:      job.Visibility,
	}
	if err := wp.webhookCli.NotifyTranscodeComplete(payload); err != nil {
		log.Printf("[worker] webhook notify failed for job %s: %v", job.ID, err)
	}
}

func resolveProfiles(names []string) []QualityProfile {
	if len(names) == 0 {
		return DefaultProfiles
	}
	var out []QualityProfile
	for _, name := range names {
		if p, ok := ProfileByName(name); ok {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return DefaultProfiles
	}
	return out
}

// parseFFmpegProgress reads FFmpeg's -progress pipe:2 output and emits
// progress percentages (0-100) based on out_time_ms lines.
// totalSeconds==0 disables percentage calculation — channel stays silent
// until FFmpeg finishes (no values emitted, just closed).
func parseFFmpegProgress(r io.Reader, totalSeconds int) <-chan int {
	ch := make(chan int, 10)
	go func() {
		defer close(ch)
		if totalSeconds <= 0 {
			// Drain the reader so the pipe doesn't block FFmpeg.
			_, _ = io.Copy(io.Discard, r)
			return
		}
		totalMS := int64(totalSeconds) * 1_000_000 // out_time_ms is in microseconds
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			line := scanner.Text()
			// -progress pipe:2 emits key=value lines; out_time_ms is microseconds elapsed.
			if !strings.HasPrefix(line, "out_time_ms=") {
				continue
			}
			val := strings.TrimPrefix(line, "out_time_ms=")
			us, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
			if err != nil || us <= 0 {
				continue
			}
			pct := int((us * 100) / totalMS)
			if pct > 99 {
				pct = 99 // 100 is emitted by the caller after cmd.Wait()
			}
			ch <- pct
		}
	}()
	return ch
}

// processPrivate makes a members-only video: one MP4 and a thumbnail, stored
// under private/ and reported as unsigned addresses (the app signs them for
// each viewer). No HLS: a signature covers one file, and HLS is many.
func (wp *WorkerPool) processPrivate(job *Job, workDir, inputPath string) error {
	if wp.privateBase == "" {
		return fmt.Errorf("private delivery is not configured (MEDIA_PRIVATE_BASE_URL)")
	}
	durationSeconds := wp.probeDuration(inputPath)
	job.SetProgress(10)

	mp4Path := filepath.Join(workDir, "video.mp4")
	if err := wp.transcodeMP4(inputPath, mp4Path, wp.hasVideoStream(inputPath)); err != nil {
		return fmt.Errorf("mp4 rendition: %w", err)
	}
	f, err := os.Open(mp4Path)
	if err != nil {
		return fmt.Errorf("open mp4: %w", err)
	}
	fi, _ := f.Stat()
	mp4Key := fmt.Sprintf("%svideos/%s/video.mp4", storage.PrivatePrefix, job.RecordID)
	err = wp.deliveryStore.PutObject(context.Background(), mp4Key, f, fi.Size(), storage.ContentTypeForKey(mp4Key), "private, max-age=3600")
	f.Close()
	if err != nil {
		return fmt.Errorf("upload mp4: %w", err)
	}
	job.SetProgress(85)

	thumbURL := ""
	thumbPath := filepath.Join(workDir, "thumbnail.jpg")
	if err := wp.extractThumbnail(inputPath, thumbPath, durationSeconds); err != nil {
		log.Printf("[transcode] thumbnail extraction failed for job %s: %v", job.ID, err)
	} else if tf, err := os.Open(thumbPath); err == nil {
		tfi, _ := tf.Stat()
		thumbKey := fmt.Sprintf("%svideos/%s/thumbnail.jpg", storage.PrivatePrefix, job.RecordID)
		if err := wp.deliveryStore.PutObject(context.Background(), thumbKey, tf, tfi.Size(), storage.ContentTypeForKey(thumbKey), "private, max-age=3600"); err != nil {
			log.Printf("[transcode] thumbnail upload failed for job %s: %v", job.ID, err)
		} else {
			thumbURL = wp.privateURL(thumbKey)
		}
		tf.Close()
	}

	mp4URL := wp.privateURL(mp4Key)
	job.SetProgress(100)
	job.SetStatus(StatusComplete)
	// video_url mirrors the MP4: the app needs one playable address and there is no HLS.
	job.SetOutput(mp4URL, thumbURL, mp4URL, durationSeconds)
	wp.persist(job)
	wp.notifyDjango(job, mp4URL, thumbURL, mp4URL, durationSeconds)
	return nil
}
