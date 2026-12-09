# NovaBase container image. Works on any container host (Fly.io, Render, Koyeb, Railway, plain Docker).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/novabase ./examples/base

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/novabase /usr/local/bin/novabase
# All data (SQLite, uploads, backups) lives here. Mount a volume on it to keep it.
VOLUME /pb_data
EXPOSE 8090
ENV PORT=8090
CMD ["sh", "-c", "exec novabase serve --http=0.0.0.0:${PORT} --dir=/pb_data"]
