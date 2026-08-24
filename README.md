# Snapchat Export Fix

**Repair your Snapchat Memories export.** Snapchat's "Download My Data" gives you your
memories — but broken for any photo library:

- 📅 **No capture dates** — every photo app sorts your memories by download day
- 📍 **No GPS** — locations exist only in a JSON file you'll never open
- ✂️ **Long recordings chopped** into anonymous ~10-second clips
- 💬 **Captions & drawings shipped separately** as transparent PNG overlays

snapfix fixes all four, locally, on your own machine. Nothing is uploaded anywhere.

## What it does

| Fix | How |
|---|---|
| Capture dates | Writes EXIF (`DateTimeOriginal` + timezone offsets) and QuickTime (`CreateDate` UTC, `Keys:CreationDate` with local offset) so **Google Photos, Apple Photos, and Immich** all show the real date |
| GPS | Writes EXIF GPS for photos; `Keys:GPSCoordinates` **and** `UserData:GPSCoordinates` for videos — the exact tag placement each app actually reads |
| Chopped recordings | Detects Multi-Snap segments (timestamp + GPS heuristic), rejoins them losslessly with ffmpeg — no re-encode when the clips allow it |
| Overlays | Your choice at import: burn the caption in **and** keep a clean copy, burn-in only, or clean only |
| Local time | Derives the real local timezone from each memory's GPS coordinates |
| File times | Sets file modification times to capture time (survives apps that ignore metadata) |
| Optional compression | Two sliders (video/image: lossless→high) with **measured** size estimates — it samples and encodes slices of *your* media, not a guess |
| GPU encoding | NVENC / Intel QSV / VAAPI / AMD AMF / VideoToolbox with functional probing and automatic CPU fallback |

Handles multi-zip exports (10 GB+, JSON only in the first zip), pre-extracted folders
(degraded-confidence matching, clearly reported), suspected My-Eyes-Only encrypted files
(delivered untouched to `unprocessed/`), and crash-safe resume for huge libraries.

## Quick start — Docker (recommended for self-hosting)

```yaml
# docker-compose.yml
services:
  snapfix:
    image: ghcr.io/snapfix/snapfix:latest
    ports: ["8080:8080"]
    volumes:
      - ./input:/input     # put your export zips here
      - ./output:/output
      - ./data:/data
```

```bash
docker compose up -d
```

Open http://localhost:8080, pick your zips, choose options, run.

GPU: uncomment the `gpus: all` (NVIDIA) or `/dev/dri` (Intel/AMD) block in
[docker-compose.yml](docker-compose.yml).

## Quick start — single binary

Download the binary for Windows / macOS / Linux from
[Releases](../../releases), then just run it:

```bash
./snapfix
```

It starts the web UI and opens your browser. ffmpeg and exiftool are found on PATH
(`snapfix tools` shows status and per-OS install commands).

### Headless CLI

```bash
snapfix scan  mydata.zip mydata-1.zip          # read-only report: matching, groups, warnings
snapfix estimate --video-compression=medium mydata.zip   # measured size projection
snapfix run   mydata.zip mydata-1.zip --out fixed/ \
              --overlays burnin_keep_clean --merge-segments \
              --video-compression lossless --hwaccel auto
```

## Configuration

| Env | Default | Purpose |
|---|---|---|
| `SNAPFIX_BIND` | `:8080` | listen address |
| `SNAPFIX_INPUT_DIR` | `/input` (Docker) / home dir | source browser jail |
| `SNAPFIX_OUTPUT_DIR` | `/output` / data dir | output parent |
| `SNAPFIX_DATA_DIR` | `/data` / OS config dir | DB, uploads, temp |
| `SNAPFIX_DEFAULT_TZ` | `UTC` | fallback timezone when a memory has no GPS |
| `SNAPFIX_AUTH_TOKEN` | *(off)* | require a bearer token on the API/UI |

## How the matching works (and why you can trust it)

Snapchat's JSON carries **no filename linkage** — only timestamps. snapfix joins
JSON↔file by capture timestamp (zip member mtimes carry it at 2-second resolution),
calibrates away whole-hour shifts from re-zipped archives, resolves same-second
collisions positionally, and labels every memory with a confidence
(`exact / loose / order-inferred / ambiguous / unmatched`). The scan report shows the
breakdown **before** anything is written. Pre-extracted folders destroy mtimes, so
matching degrades to per-day positional assignment — loudly flagged, with times
dropped where they'd be guesses.

## Development

```bash
go test ./...                      # unit tests (no external tools needed)
go test -tags=integration ./...    # golden metadata / concat / engine tests (ffmpeg+exiftool)
cd web && npm install && npm run dev   # frontend dev server (Go API on :8080)
```

Everything heavy runs through battle-tested native tools — ffmpeg and exiftool —
orchestrated by Go with a GPU/CPU dual-lane encoder scheduler and a persistent
exiftool process pool.

## License

[MIT](LICENSE). Bundles nothing; the Docker image installs ffmpeg (GPL build) and
exiftool (Artistic/GPL) from Debian.
