FROM golang:1.27-alpine AS builder

WORKDIR /src

COPY go.mod ./
RUN go mod download

COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/excalidraw-storage-server . \
    && mkdir -p /out/data


FROM gcr.io/distroless/static-debian13:nonroot

ENV PORT=8080 \
    DATA_DIR=/data

COPY --from=builder /out/excalidraw-storage-server /excalidraw-storage-server
COPY --from=builder --chown=nonroot:nonroot /out/data /data

VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["/excalidraw-storage-server"]
