# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
# Which ./cmd/<CMD> to build: server (default) or transcript-sim (the test bench).
ARG CMD=server
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/${CMD} \
 && mkdir -p /out/data/assets

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /server
# Pre-create the assets dir owned by nonroot so the named volume inherits writable perms.
COPY --from=build --chown=65532:65532 /out/data /data
EXPOSE 8080
USER 65532
ENTRYPOINT ["/server"]
