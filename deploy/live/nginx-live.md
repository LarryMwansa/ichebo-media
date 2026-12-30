# Live streaming: nginx (inside the existing video.ichebo.org server block)

Status: proposed, NOT applied. Add only these two locations; do not edit the existing `/media/`, `/hls/` or `/p/` ones.
The `$ichebo_private_key` include is the same root-only file already used for `/p/`.

```
# Public live: playlist and segments straight from MediaMTX (HLS listens on localhost only).
location ^~ /live/ {
    proxy_pass http://127.0.0.1:8888/live/;
    proxy_buffering off;
    add_header Cache-Control "no-cache";
    add_header Access-Control-Allow-Origin "*";
}

# Members-only live: the signature is in the path, so every playlist and segment the player fetches by
# relative address carries it. token = base64url(md5_binary("<expires><session id> <secret>")), no padding.
location ~ ^/lp/(?<exp>[0-9]+)/(?<tok>[A-Za-z0-9_-]+)/(?<sid>[0-9a-f-]{36})/(?<rest>.+)$ {
    secure_link          $tok,$exp;
    secure_link_md5      "$exp$sid $ichebo_private_key";
    if ($secure_link = "")  { return 403; }
    if ($secure_link = "0") { return 410; }
    proxy_pass http://127.0.0.1:8888/private/$sid/$rest;
    proxy_buffering off;
    add_header Cache-Control "no-cache";
    add_header Access-Control-Allow-Origin "*";
}
```
Port 8888 must stay on localhost (see `hlsAddress` in mediamtx.yml). Only 1935/tcp is opened to the world.

## Verify
1. Existing video unchanged: `/media/videos/<id>/video.mp4` is 200.
2. `/live/x/index.m3u8` is 404 (not 502). `/lp/1/abc/<36-char id>/index.m3u8` is 403 or 410.
3. Publishing with a wrong key is refused; with the right key the stream appears.
4. A members-only stream: its `/live/<id>/` address is 404, its signed `/lp/...` address plays, an expired one is 410.
