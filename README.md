# excalidraw-storage-server

Self-hosted storage backend for **Excalidraw share links** ("Export → Shareable link").

The official Excalidraw app uploads shared scenes to `https://json.excalidraw.com/api/v2/`.
Without internet access, or if you don't want your data on that server, share links don't work.
This server implements the same small API, so share links work on-premise.

The scene is compressed and **encrypted in the browser** before it is uploaded. The key is only part of
the URL hash (`#json=<id>,<key>`), which the browser never sends to a server. This server
only stores opaque bytes and can't read them.

> **Limitation:** Images embedded in a shared scene are uploaded by the app to Firebase Storage instead of this API.
> Until that is replaced, share links on-premise work for drawings **without images**.

## API

| Method | Path              | Description                                                                         |
|--------|-------------------|-------------------------------------------------------------------------------------|
| `POST` | `/api/v2/post/`   | Stores the request body. Responds `{"id": "<id>"}`                                  |
| `GET`  | `/api/v2/<id>`    | Returns the stored bytes, or `404`                                                  |
| `GET`  | `/healthz`        | Liveness/readiness probe (`204`)                                                    |

If the body is bigger than `MAX_UPLOAD_BYTES`, the response is `413` with
`{"error_class":"RequestTooLargeError"}`, which the app shows as "scene too big".

## Configuration

| Variable           | Default    | Description                                                        |
|--------------------|------------|--------------------------------------------------------------------|
| `PORT`             | `8080`     | HTTP port                                                          |
| `DATA_DIR`         | `/data`    | Directory for the stored scenes (mount a volume / PVC here)        |
| `MAX_UPLOAD_BYTES` | `10485760` | Maximum size of one scene in bytes (10 MiB)                        |
| `CORS_ORIGIN`      | `*`        | Value of `Access-Control-Allow-Origin`; empty disables the header  |

The image runs as non-root user `65532` on a distroless base. The data directory must be writable by that user.

## Usage

```sh
docker run -p 8080:8080 -v excalidraw-share:/data pmoscode/excalidraw-storage-server:latest
```

Then point the [Excalidraw image](https://github.com/pmoscode-helm/excalidraw-docker) to it:

```sh
APP_BACKEND_V2_NEW_URL=https://excalidraw.example.com/api/v2/
```

The easiest setup is to route `/api/v2/` of the Excalidraw host to this server (for example with an Ingress path),
so the app and the API share one origin.

## Development

```sh
task test   # go vet + go test -race
task run    # runs the server on :8080 with ./data as storage
task build  # builds the Docker image
```
