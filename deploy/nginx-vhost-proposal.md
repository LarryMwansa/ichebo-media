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

## Proposal

1. **Keep `/hls/` as the canonical video-URL path.** It is what `mediad`
   itself and the webhook payloads (`hls_url`, `video_url`) already build
   URLs against, and it maps directly onto the `videos/{record_id}/...`
   object-key convention described in `pkg/hls`. No code or nginx change
   needed for this — it's already the case.
2. **Keep `/media/` working as-is for now** (no removal) since it is already
   relied on without a known regression, but do not use it for any new URL
   mediad or Django constructs going forward — treat it as a legacy alias
   only. If nothing in `ichebo-app` or elsewhere turns out to depend on
   `/media/` after a search, it can be dropped in a later change to shrink
   the exposed surface; that search is outside this renovation.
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

## Nothing to apply yet

No file in `/etc/nginx/` was changed, and no `nginx -s reload` or similar was
run. This file documents findings and a recommendation for the owner to
approve; `deploy/nginx-media.conf` in this repo is unchanged.
