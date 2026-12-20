# NovaBase container image. Works on any container host (Fly.io, Render, Koyeb, Railway, plain Docker).
FROM golang:1.27-alpine3.25 AS build
WORKDIR /src
COPY go.mod go.sum ./
# The root module has local replacements; their manifests are needed here too.
COPY third_party/dbx/go.mod third_party/dbx/go.sum ./third_party/dbx/
COPY third_party/anet/go.mod ./third_party/anet/
# Optional trusted mirror. With no override, Go uses its default proxy and checksum policy.
ARG GOPROXY
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -mod=readonly -tags nodynamic -trimpath -ldflags="-s -w" -o /out/novabase ./examples/base

FROM alpine:3.25
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 novabase \
    && adduser -S -D -H -u 10001 -G novabase novabase \
    && mkdir -m 0700 /pb_data \
    && chown 10001:10001 /pb_data
COPY --from=build /out/novabase /usr/local/bin/novabase
# All data (SQLite, uploads, backups) lives here. Mount a volume on it to keep it.
VOLUME /pb_data
EXPOSE 8090
ENV PORT=8090
USER 10001:10001
# The app listens inside the container for managed ingress; do not publish this
# HTTP port to public host interfaces. Compose publishes it on host loopback.
CMD ["sh", "-c", "test -w /pb_data || { echo '/pb_data is not writable by UID/GID 10001; see docs/docker.md' >&2; exit 1; }; exec novabase serve --http=0.0.0.0:${PORT} --dir=/pb_data"]
