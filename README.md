# printer-cam-control

A small service for a USB camera on a Prusa printer. It sits in front of a
[ustreamer](https://github.com/pikvm/ustreamer) MJPEG stream and adds:

- a web page with the live stream, a **Start/Stop** button and an **Auto** switch,
- **auto mode**: the camera runs while PrusaLink reports an active print and stops a grace
  period (default 10 min) after it ends, which frees the camera and turns its LED off,
- **timelapse recordings** with a player and a history page; **Auto-record** starts one with each print
  and ends it a couple of minutes after the print finishes,
- **YouTube live stream** with a **Go live** button; **Auto-stream prints** goes live with each print,
- the printer's **live values** below the video (with PrusaLink): job, progress, time left, temperatures, Z height,
  speed, flow and fans,
- **Prusa Connect snapshots**: while the camera runs, a snapshot is uploaded every 10 s. The **Send to Prusa Connect** checkbox (on by default) switches this off.

The live view keeps the camera's resolution and frame rate, but compresses each frame harder: 1080p at 30 fps
takes about 16 Mbit/s per viewer instead of 50. The frames are compressed once for all viewers, and only while somebody watches; that costs about half a CPU
core on an x86 server.
The live view pauses while the page is hidden or its window has no focus, so only the screen you are looking at
uses bandwidth.

A manual Start/Stop overrides auto mode until the printer next changes between active and idle.
If the printer does not answer at all (powered off, no network) for `OFFLINE_AFTER` (2 min), it counts as `OFFLINE` and the
camera stops without a grace period (that only applies after a finished print). Shorter outages change nothing. If it answers with an HTTP error (wrong API key, server error), auto
mode shows the error and leaves the camera as it is.

## Recordings

A recording is a timelapse: every `RECORD_INTERVAL` (10 s) a snapshot goes into ffmpeg, which writes an H.264
MP4 that plays back at 30 fps, so a 10-hour print becomes about two minutes of video of a few tens of MB.
Frames are piped straight to ffmpeg, so nothing piles up on disk, and a crash leaves a playable file.

- **Record** on the Live tab starts and stops one by hand (the camera must run).
- **Auto-record prints** (needs PrusaLink) starts a recording when a print starts and ends it
  `RECORD_TAIL` (2 min) after the print ends, or as soon as the printer counts as offline. Stopping an auto
  recording by hand keeps it from restarting until the printer changes state.
- One print gives one recording: if a restart or an outage cut it off, auto-record continues the same video
  (matched by the PrusaLink job ID, within 24 h).
- The **History** tab lists recordings with thumbnail, length and size, plays them (seeking works), and
  offers Download and Delete. Recordings are kept until you delete them; the page shows the used and free space.
  The running one is marked **Current print** (or **Recording now** for a manual one) and plays what it has so
  far, from about 20 frames on.
- The thumbnail is the last frame of the print before the bed moves away (PrusaLink's Z height tells); without
  PrusaLink it is the first frame.
- A recording is named after the print job when PrusaLink reports one (`GET /api/v1/job`), otherwise by date.

Recordings live in `RECORD_DIR` (`/data/recordings`), so keep `/data` on a volume with room. The image
contains ffmpeg; without it recording is switched off.

## YouTube live stream

Set `YOUTUBE_STREAM_KEY` to the stream key from YouTube Studio (**Create → Go live → Stream**); your channel must
have live streaming enabled. Title, description and visibility are set in Studio too. Check that **Enable
Auto-start** is on there, otherwise YouTube shows the stream only as a preview, and consider **Unlisted** or
**Private**: the camera shows whatever is in front of it.

- **Go live** on the Live tab starts and ends the stream by hand (the camera must run).
- **Auto-stream prints** (needs PrusaLink, off by default) goes live when a print starts and ends the stream
  `YOUTUBE_TAIL` (2 min) after the print ends, or as soon as the printer counts as offline. Ending a stream by hand
  during a print keeps it ended until the printer changes state.
- Stopping the camera ends the stream. A dropped or stalled connection is retried until you end it.
- A stream started by hand does not survive a restart of the service.

ffmpeg encodes the camera to H.264 in software (30 fps, `YOUTUBE_BITRATE`, silent audio). That is fine on an x86
machine but too much for a small board at 1080p. The key is never shown or logged by the service, but it is part of
the ffmpeg command line, so anyone who can list processes on the host can read it.

## Install on a phone

The page is an installable web app. Open it over HTTPS in Chrome or Safari and choose "Install app" (Android) or "Add to Home Screen" (iOS). It opens full screen with its own icon. Nothing is cached offline: the page, the API and the stream are always live. If the page sits behind a login proxy, the manifest is requested with credentials so the proxy session applies.

## Run

The service starts and stops the camera container through the Docker socket, so mount it and
give the container user the socket's group. Treat access to the socket as root on the host:
run this behind your own authentication (reverse proxy, VPN) and do not expose it.

```yaml
services:
  ustreamer:
    image: pikvm/ustreamer:v6.66
    container_name: ustreamer
    restart: unless-stopped
    devices: ["/dev/video0:/dev/video0"]
    command: [--device=/dev/video0, --format=MJPEG, --encoder=HW, --resolution=1920x1080,
              --desired-fps=30, --host=0.0.0.0, --port=1984, --persistent, --slowdown]

  control:
    image: ghcr.io/semptic/printer-cam-control:latest
    restart: unless-stopped
    ports: ["8080:8080"]
    group_add: ["<gid of the docker group>"]
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ./data:/data            # must be writable by uid 65532
    environment:
      STREAM_URL: http://ustreamer:1984
      PRUSALINK_URL: http://<printer>
      PRUSALINK_API_KEY: <key>
      CONNECT_TOKEN: <Prusa Connect camera token>
      CONNECT_FINGERPRINT: <any stable random string>
      YOUTUBE_STREAM_KEY: <stream key>   # optional
```

## Configuration (environment)

| Variable | Default | Meaning |
|---|---|---|
| `LISTEN_ADDR` | `:8080` | listen address |
| `STREAM_URL` | `http://ustreamer:1984` | ustreamer base URL (`/stream`, `/snapshot`) |
| `LIVE_QUALITY` | `10` | JPEG quality of the live view, ffmpeg scale `2` (best) to `31` (smallest); `0` sends the camera's frames unchanged |
| `CAMERA_CONTAINERS` | `ustreamer` | comma-separated containers to start/stop; the first is the capture process |
| `DOCKER_SOCKET` | `/var/run/docker.sock` | Docker Engine socket |
| `STATE_FILE` | `/data/state.json` | stores the page's checkboxes and a manual override |
| `PRUSALINK_URL`, `PRUSALINK_API_KEY` | unset | enable auto mode (reads `GET /api/v1/status`, header `X-Api-Key`) |
| `ACTIVE_STATES` | `PRINTING,PAUSED,BUSY,ATTENTION` | printer states that count as "printing" |
| `OFFLINE_AFTER` | `2m` | how long the printer must not answer before it counts as offline |
| `IDLE_GRACE` | `10m` | time after a print ends before auto stops the camera |
| `POLL_INTERVAL` | `30s` | how often the printer is polled |
| `RECORD_DIR` | `/data/recordings` | where recordings are stored |
| `RECORD_INTERVAL` | `10s` | time between timelapse frames (smaller = slower playback, bigger files) |
| `RECORD_TAIL` | `2m` | how long auto-record continues after a print ends |
| `YOUTUBE_STREAM_KEY` | unset | enable the YouTube live stream (secret) |
| `YOUTUBE_URL` | `rtmps://a.rtmps.youtube.com:443/live2` | RTMP(S) ingest address, without the key |
| `YOUTUBE_BITRATE` | `4500k` | video bitrate (`4500k`, `6M`); higher is sharper |
| `YOUTUBE_TAIL` | `2m` | how long auto-stream continues after a print ends |
| `CONNECT_TOKEN`, `CONNECT_FINGERPRINT` | unset | enable the Prusa Connect upload |
| `UPLOAD_INTERVAL` | `10s` | snapshot upload interval |

Durations take Go syntax (`90s`, `10m`) or plain seconds.

## Security

`POST /api/*` requires the header `X-Requested-With: printer-cam-control`, which a browser cannot add
to a cross-site request, and the server sends no CORS headers. There is no login of its own:
put it behind something that authenticates.

## Release

Create a GitHub release; its tag must look like `v1.2.3`:

```bash
gh release create v1.2.3 --generate-notes
```

Publishing the release triggers the workflow, which runs the tests, pushes a multi-arch image to
`ghcr.io/semptic/printer-cam-control` (`1.2.3`, `1.2` and `latest`) and attaches the linux binaries
and `SHA256SUMS` to the release.

## Develop

`shell.nix` provides Go; with [direnv](https://direnv.net), run `direnv allow` once. The ffmpeg tests need
`ffmpeg` and `ffprobe` on the `PATH` and are skipped without them.

```bash
go vet ./... && go test -race ./...
```
