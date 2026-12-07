# excalidraw-storage-server

Self-hosted storage backend for **Excalidraw share links** ("Export → Shareable link"), including the images in them.

The official Excalidraw app uploads shared scenes to `https://json.excalidraw.com/api/v2/` and images to
Firebase Storage (`firebasestorage.googleapis.com`). Without internet access, or if you don't want your data on
these servers, share links don't work. This server implements the parts of both APIs the app uses, so share links
work on-premise. Images in collaboration rooms are supported too.

Scenes and images are compressed and **encrypted in the browser** before they are uploaded. The key is only part of
the URL hash (`#json=<id>,<key>`), which the browser never sends to a server. This server
only stores opaque bytes and can't read them.

## API

Share link scenes (replaces `json.excalidraw.com`):

| Method | Path            | Description                                        |
|--------|-----------------|----------------------------------------------------|
| `POST` | `/api/v2/post/` | Stores the request body. Responds `{"id": "<id>"}` |
| `GET`  | `/api/v2/<id>`  | Returns the stored bytes, or `404`                 |

If the body is bigger than `MAX_UPLOAD_BYTES`, the response is `413` with
`{"error_class":"RequestTooLargeError"}`, which the app shows as "scene too big".

Files (replaces Firebase Storage, only what the app uses):

| Method | Path                                    | Description                                         |
|--------|-----------------------------------------|-----------------------------------------------------|
| `POST` | `/v0/b/<bucket>/o?name=<path>`          | Multipart upload as sent by the Firebase SDK        |
| `GET`  | `/v0/b/<bucket>/o/<path>?alt=media`     | Returns the file                                    |

Only these paths are accepted:

- `files/shareLinks/<scene id>/<file id>`: only for scenes stored on this server.
- `files/rooms/<room id>/<file id>`: images in collaboration rooms; can be disabled with `ALLOW_ROOM_FILES=false`.

Files are never overwritten; the first upload wins. The bucket name is ignored.

`GET /healthz` answers `204` for liveness/readiness probes.

## Configuration

| Variable           | Default    | Description                                                        |
|--------------------|------------|--------------------------------------------------------------------|
| `PORT`             | `8080`     | HTTP port                                                          |
| `DATA_DIR`         | `/data`    | Directory for the stored scenes and files (mount a volume / PVC here) |
| `MAX_UPLOAD_BYTES` | `10485760` | Maximum size of one scene in bytes (10 MiB)                        |
| `MAX_FILE_UPLOAD_BYTES` | `5242880` | Maximum size of one file upload in bytes (the app limits files to 4 MiB) |
| `ALLOW_ROOM_FILES` | `true`     | Accept images of collaboration rooms                               |
| `CORS_ORIGIN`      | `*`        | Value of `Access-Control-Allow-Origin`; empty disables the header  |
| `RETENTION_DAYS`   | `0`        | Delete share links (scene and images) not stored or opened for this many days; `0` keeps them forever |
| `ROOM_FILES_RETENTION_DAYS` | `0` | Delete images of collaboration rooms this many days after their upload; `0` keeps them forever |
| `MAX_STORAGE_BYTES` | `0`       | Refuse new uploads when all stored data reaches this size; `0` means no limit |
| `CLEANUP_INTERVAL` | `1h`       | How often expired data is deleted (Go duration, at least `1m`)     |

## Cleanup and storage limit

Nothing is deleted by default. With `RETENTION_DAYS`, a share link expires when it was neither created nor opened
for that many days: opening a link postpones its expiry, so links that are still in use stay. Its images are
deleted together with it. Images of collaboration rooms belong to no stored scene and expire by upload date
(`ROOM_FILES_RETENTION_DAYS`).

The cleanup runs at start and every `CLEANUP_INTERVAL`. It also removes images whose share link is gone and
temporary files left over from interrupted uploads.

`MAX_STORAGE_BYTES` is a soft limit: when it is reached, new scenes are refused with `507`
(the app shows "couldn't create shareable link") and new images too; existing links keep working.
Uploads running at the same moment may exceed it slightly, so set it a bit below the volume size.

The image runs as non-root user `65532` on a distroless base. The data directory must be writable by that user.

## Usage

```sh
docker run -p 8080:8080 -v excalidraw-share:/data pmoscode/excalidraw-storage-server:latest
```

Then point the [Excalidraw image](https://github.com/pmoscode-helm/excalidraw-docker) to it:

```sh
# scenes: URL prefix of the scene API
APP_BACKEND_V2_NEW_URL=https://excalidraw.example.com/api/v2/
# images: only the host (and port); the Firebase SDK always uses https
APP_FIREBASE_STORAGE_NEW_HOST=excalidraw.example.com
```

The easiest setup is to route `/api/v2/` and `/v0/b/` of the Excalidraw host to this server (for example with
Ingress paths), so the app and the server share one origin.

> **HTTPS is required for images.** The Firebase SDK always uploads via `https://<host>`. Share links themselves
> need a secure context anyway (HTTPS or `localhost`) because the browser encrypts them with WebCrypto.

## Development

```sh
task test   # go vet + go test -race
task run    # runs the server on :8080 with ./data as storage
task build  # builds the Docker image
```
