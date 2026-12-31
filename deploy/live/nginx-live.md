# Live streaming: nginx (inside the existing video.ichebo.org server block)

Status: applied 31 Dec (with the two header changes below, made during the live test). Add only these two locations; do not edit the existing `/media/`, `/hls/` or `/p/` ones.
The `$ichebo_private_key` include is the same root-only file already used for `/p/`.

```
# Public live: playlist and segments straight from MediaMTX (HLS listens on localhost only).
location ^~ /live/ {
    proxy_pass http://127.0.0.1:8888/live/;
    proxy_buffering off;
    add_header Cache-Control "no-cache";
    # No Access-Control-Allow-Origin here: MediaMTX (hlsAllowOrigins) already sends it, and a second one makes browsers refuse the response.
}

# The regex is in double quotes because it contains {36}. Members-only live: the signature is in the path, so every playlist and segment the player fetches by
# relative address carries it. token = base64url(md5_binary("<expires><session id> <secret>")), no padding.
location ~ "^/lp/(?<exp>[0-9]+)/(?<tok>[A-Za-z0-9_-]+)/(?<sid>[0-9a-f-]{36})/(?<rest>.+)$" {
    secure_link          $tok,$exp;
    secure_link_md5      "$exp$sid $ichebo_private_key";
    if ($secure_link = "")  { return 403; }
    if ($secure_link = "0") { return 410; }
    # $is_args$args keeps ?session=... and ?cookieCheck=1; without it MediaMTX redirects forever.
    proxy_pass http://127.0.0.1:8888/private/$sid/$rest$is_args$args;
    # MediaMTX 1.23 answers the first playlist request with a redirect to /private/...; keep it inside the signed path.
    proxy_redirect ~^/private/([0-9a-f-]+)/(.*)$ /lp/$exp/$tok/$1/$2;
    proxy_buffering off;
    add_header Cache-Control "no-cache";
    # MediaMTX already echoes the exact request Origin, which the player's cookie-based HLS session needs cross-origin.
    # Adding our own "*" gave two allow-origin headers, which browsers reject for a credentialed request. Only add the credentials flag.
    add_header Access-Control-Allow-Credentials "true";
}
```
Port 8888 must stay on localhost (see `hlsAddress` in mediamtx.yml). Only 1935/tcp is opened to the world.

## OBS settings that worked (31 Dec)
Output mode Advanced, keyframe interval 2 s, bitrate 2500 Kbps (Advanced mode defaults to 6000 and stalls), x264, AAC. About 7 s behind live.
Note: nginx `add_header` only applies to successful responses, so check headers on a real playlist fetch while a stream is live, not on a 404 or 403.

## Verify
1. Existing video unchanged: `/media/videos/<id>/video.mp4` is 200.
2. `/live/x/index.m3u8` is 404 (not 502). `/lp/1/abc/<36-char id>/index.m3u8` is 403 or 410.
3. Publishing with a wrong key is refused; with the right key the stream appears.
4. A members-only stream: its `/live/<id>/` address is 404, its signed `/lp/...` address plays, an expired one is 410.

Tested 30 Dec on MediaMTX v1.23.0 + nginx 1.24 (stub app, ffmpeg test stream): signed playlist, media playlist and segments 200; bad token 403; expired 410; the public `/live/<id>/` address of a members-only stream 404.
