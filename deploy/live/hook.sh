#!/bin/sh
# MediaMTX calls this with "start" or "end"; MTX_PATH is live/<id> or private/<id>.
# MEDIA_ENGINE_API_KEY comes from the service's EnvironmentFile (never printed here).
id="${MTX_PATH#*/}"
curl -fsS -m 10 -X POST "http://127.0.0.1:8090/engine/stream/$1" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $MEDIA_ENGINE_API_KEY" \
  -d "{\"stream_key\":\"$id\",\"record_id\":\"$id\",\"tenant_id\":\"\",\"hls_base_url\":\"https://video.ichebo.org/$MTX_PATH/index.m3u8\"}" >/dev/null
