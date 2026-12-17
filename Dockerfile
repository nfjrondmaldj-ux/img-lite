# Stage 1: Build Vue 3 + Tailwind v4 Frontend
FROM node:22-alpine AS web-builder
WORKDIR /web
COPY web/package.json ./
RUN npm install --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Stage 2: Build Pure Static Go Binary with Embedded SPA
FROM golang:1.23-bookworm AS go-builder
WORKDIR /src
COPY go.mod ./
COPY main.go ./
COPY internal/ ./internal/
COPY --from=web-builder /web/dist ./web/dist
RUN go mod tidy && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/lsky-lite .

# Stage 3: Minimal Runtime Image (~55MB total, with Google libwebp cwebp + Chinese watermark font)
FROM debian:trixie-slim
ENV TZ=Asia/Shanghai \
    DATA_DIR=/data \
    LISTEN_ADDR=:80
RUN apt-get update -qq && \
    apt-get install -y --no-install-recommends ca-certificates tzdata webp fonts-wqy-zenhei && \
    rm -rf /var/lib/apt/lists/* && \
    mkdir -p /data
COPY --from=go-builder /out/lsky-lite /usr/local/bin/lsky-lite
VOLUME ["/data"]
EXPOSE 80
ENTRYPOINT ["/usr/local/bin/lsky-lite"]
