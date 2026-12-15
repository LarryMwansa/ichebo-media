# Members-only (private) video delivery: nginx

Status: proposed, NOT applied. Apply only on the owner's go, after the read-only checks below.

## How it works
- mediad stores a private video under the bucket prefix `private/videos/<record>/` (MP4 + thumbnail only, no HLS) and reports the *unsigned* address `https://video.ichebo.org/p/videos/<record>/video.mp4` to the app.
- The app adds `?md5=<token>&expires=<unix time>` for each signed-in viewer who may see the video (valid about 2 hours).
- nginx serves `/p/` only when the token matches. Without a valid token: 403. Expired: 410.
- `/media/private/` (the old public alias reaching the bucket root) must be blocked so private keys can never be reached without a signature.

## Token (the app and nginx must agree)
`token = base64url( md5_binary( "<expires><uri> <secret>" ) )` with no padding, where `<uri>` is the path only, e.g. `/p/videos/<record>/video.mp4`.
The secret lives in the nginx config on the video server and in the app's environment as `MEDIA_DELIVERY_SIGNING_KEY`. Never in git.

## nginx (inside the existing `video.ichebo.org` server block)
```
# 1. Private keys are never reachable through the public bucket alias.
location ^~ /media/private/ { return 404; }

# 2. Signed, expiring delivery. The key lives in a root-only file (mode 600) that holds
#    one line:  set $ichebo_private_key "<key>";   and is included in the server block:
include /etc/nginx/ichebo-private-key.conf;
location /p/ {
    secure_link          $arg_md5,$arg_expires;
    secure_link_md5      "$secure_link_expires$uri $ichebo_private_key";
    if ($secure_link = "")  { return 403; }
    if ($secure_link = "0") { return 410; }

    proxy_pass http://127.0.0.1:9000/ics-media-delivery/private/;
    # Copy the proxy headers and Range handling from the existing /media/ block.
    add_header Cache-Control "private, max-age=3600";
}
```
`proxy_pass` with a URI strips `/p/`, so `/p/videos/<id>/video.mp4` reads `private/videos/<id>/video.mp4`.

## Read-only checks before applying (no changes)
1. `nginx -V 2>&1 | grep -o with-http_secure_link_module` prints the module name.
2. MinIO listens on 127.0.0.1 only (`ss -ltnp | grep 9000`), so the only way in is through nginx.
3. `curl -sI https://video.ichebo.org/media/videos/<existing id>/video.mp4` is 200 today (public videos must keep working).

## Verify after applying
1. Existing public video still plays: `/media/videos/<id>/video.mp4` is 200.
2. `/p/videos/<private id>/video.mp4` with no token: 403.
3. `/media/private/videos/<private id>/video.mp4`: 404.
4. With a valid token: 200, and a `Range: bytes=0-99` request gives 206.
5. With an expired token: 410. With a changed path or changed expiry: 403.
