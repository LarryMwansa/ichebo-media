# ichebo-media

The Ichebo video service ("mediad"). It receives video uploads in chunks, converts them with ffmpeg
(an MP4 rendition plus a thumbnail, HLS as a fallback), stores the files in S3-compatible storage (MinIO)
and tells the Ichebo app when a video has finished or failed.

It has no user interface on purpose. People upload and manage video only through the Ichebo Workspace
(Media > Upload video). This service owns files, conversion and delivery. The app owns people,
permissions, titles, lessons and notices.

## Talks to the app through two calls only
1. App to service: an authenticated "start this upload" call (`/engine/*`, bearer token).
2. Service to app: a "finished or failed" callback (default path `/media/callbacks/transcode/`).
   A failed callback carries a short, sanitised `error` text.

## Layout
- `cmd/mediad` the service entry point
- `pkg/` upload, transcode, storage, webhook, state, health, config
- `deploy/` systemd unit, deploy script, nginx proposal
- `.env.example` configuration (never commit real values)

## Test
`go test ./...` (the end-to-end test needs ffmpeg).

History was carried over from `ichebo-platform/ichebo-media` (branch `media-engine-renovation`).
