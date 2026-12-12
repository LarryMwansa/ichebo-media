# nginx vhost — proposed changes (not applied)

Item 8 of the media-engine renovation. This documents the current live
config on `video.ichebo.org` (46.62.211.72, read via `sudo -n cat
/etc/nginx/sites-enabled/*`) and proposes changes. **Nothing here has been
applied to the live server.**

## Current state (verified read-only)

There is exactly one server block, for `video.ichebo.org`. It carries four
proxied locations: `/engine/`, `/upload`, `/health`, and two that reach the
MinIO delivery bucket directly:

```
location /hls/ {
    proxy_pass http://127.0.0.1:9000/ics-media-delivery/videos/;
    ...
}

location /media/ {
    proxy_pass http://127.0.0.1:9000/ics-media-delivery/;
    ...
}
```

`/hls/{id}/index.m3u8` and `/media/videos/{id}/index.m3u8` resolve to the
same MinIO object — `/media/` is `/hls/` with one extra `videos/` segment,
because `/media/` proxies to the bucket root while `/hls/` proxies straight
into the `videos/` prefix. Both paths are live and both work today.

**`media.ichebo.org` has no server block of its own.** DNS for it points at
the same IP (46.62.211.72), and because there is only one HTTPS server block
on the host, nginx falls back to it as the implicit default — so
`https://media.ichebo.org/health` returns `200` today, but the TLS
certificate it presents is `video.ichebo.org`'s (`CN=video.ichebo.org`, no
`media.ichebo.org` in its SAN list). `curl -k` or a tool that skips
certificate hostname verification won't notice; a real browser will show a
certificate-mismatch warning or hard failure. This means **`media.ichebo.org`
does not actually work correctly for a real client today**, even though a
blind health check against it returns 200. This contradicts an unstated
assumption that `media.ichebo.org` is a working alternate hostname — it is
not, as currently configured.

**Correction to an earlier version of this document:** it previously claimed
`/hls/` was the canonical path `mediad` builds URLs against. That's backwards.
`S3Store.GetPublicURL` returns `MEDIA_CDN_BASE_URL + "/" + key`, and `key`
already includes the `videos/` prefix (e.g. `videos/{id}/index.m3u8`). Since
production's `MEDIA_CDN_BASE_URL` points at the bucket-root path, the URLs
`mediad` actually emits in production are `/media/videos/{id}/...`, not
`/hls/{id}/...`. `/hls/` is live and technically usable, but nothing in
`mediad` currently constructs URLs against it.

## Proposal

1. **Keep `/media/` as the canonical video-URL path** — see correction above;
   it's what `mediad` already builds URLs against via `MEDIA_CDN_BASE_URL`.
   No code or nginx change needed for this — it's already the case.
2. **Keep `/hls/` working as-is for now** (no removal) in case anything
   outside `mediad` depends on it, but don't build any new URL against it —
   treat it as a legacy alias only. If nothing in `ichebo-app` or elsewhere
   turns out to depend on `/hls/` after a search, it can be dropped in a
   later change to shrink the exposed surface; that search is outside this
   renovation.
3. **For `media.ichebo.org`, pick one:**
   - **(a) Remove it** from `MEDIA_DELIVERY_HOSTS` in the `ichebo-app`
     settings (that setting lives in the other repo, so this is a
     recommendation only, not a change made here) if nothing actually needs
     a second hostname. Simplest, and matches the fact that it isn't really
     working today.
   - **(b) Give it a correct vhost** if a second hostname is wanted (e.g. for
     a future CDN split): issue a certificate that covers both
     `video.ichebo.org` and `media.ichebo.org` (a SAN cert, or a second
     `certbot` run adding `-d media.ichebo.org`), then add a `server_name
     video.ichebo.org media.ichebo.org;` to the existing block (or a
     dedicated block reusing the same `location` directives) so the
     certificate matches the hostname actually served.

   Recommendation: **(a)**, unless there's a concrete reason to keep a
   second public hostname — the current setup gives no real benefit and a
   silent certificate-hostname mismatch is worse than not having the second
   host at all.

## Proposed CORS snippet for `/hls/` and `/media/` (not applied)

Item added as part of the MP4/thumbnail fix task. `mediad` itself never sets
CORS headers on delivered objects — nginx's `/hls/` and `/media/` locations
proxy straight to MinIO, which doesn't add them either, so a browser fetching
a manifest, segment, thumbnail, or the new MP4 cross-origin (from
`workspace.ichebo.org` or `paraclete.ichebo.org`) currently relies on there
being no CORS enforcement for simple range-less GETs, and would fail outright
for anything that needs a preflight (e.g. a `Range` request on Safari/iOS).

This is a proposed `location` block addition only — nothing below has been
applied to the live server.

```nginx
# Add inside both the /hls/ and /media/ location blocks on video.ichebo.org.
map $http_origin $media_cors_origin {
    default                                   "";
    "https://workspace.ichebo.org"            $http_origin;
    "https://paraclete.ichebo.org"            $http_origin;
    "https://ichebo.org"                      $http_origin;
}

location /hls/ {
    proxy_pass http://127.0.0.1:9000/ics-media-delivery/videos/;

    # Only ever echo back one of the three allowed origins above — never "*"
    # and never $http_origin unconditionally, since that would let any site
    # read these responses with credentials-adjacent fetch modes.
    add_header Access-Control-Allow-Origin  $media_cors_origin always;
    add_header Access-Control-Allow-Methods "GET, HEAD, OPTIONS" always;
    add_header Access-Control-Allow-Headers "Range" always;
    add_header Access-Control-Expose-Headers "Content-Length, Content-Range" always;
    add_header Accept-Ranges "bytes" always;

    if ($request_method = OPTIONS) {
        add_header Access-Control-Allow-Origin  $media_cors_origin always;
        add_header Access-Control-Allow-Methods "GET, HEAD, OPTIONS" always;
        add_header Access-Control-Allow-Headers "Range" always;
        add_header Access-Control-Max-Age 86400 always;
        return 204;
    }

    # MinIO already sets a Content-Type header for each object (once mediad's
    # PutObject calls pass one — see pkg/storage.ContentTypeForKey); this
    # location should not override it with proxy_hide_header/add_header on
    # Content-Type, or every file reverts to octet-stream again.
    ...
}

location /media/ {
    proxy_pass http://127.0.0.1:9000/ics-media-delivery/;
    # same add_header / map block as /hls/ above
    ...
}
```

Notes:
- `$media_cors_origin` resolves to `""` for any origin not in the three
  allow-listed ones, so `Access-Control-Allow-Origin` is sent empty — the
  browser then blocks the response, which is the intended deny-by-default
  behavior for any other origin.
- `always` on each `add_header` is required so the header is also sent on
  non-2xx responses (403/404 from MinIO), which nginx otherwise suppresses.
- This only needs applying once both locations' existing `proxy_pass` and
  any other directives are preserved; the snippet above shows additions, not
  a full block replacement.

## Nothing to apply yet

No file in `/etc/nginx/` was changed, and no `nginx -s reload` or similar was
run. This file documents findings and a recommendation for the owner to
approve; `deploy/nginx-media.conf` in this repo is unchanged.
