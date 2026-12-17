# Stage 1: Build Vue 3 + Tailwind v4 Frontend
FROM node:24.24.0-bookworm-slim@sha256:115c0283a4266dd3efe6c0cd3841738842d8fd66fb8b4fd2eebbaee2ff7d27b8 AS web-builder
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Stage 2: Build Pure Static Go Binary with Embedded SPA
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS go-builder
WORKDIR /src
ENV GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY main.go ./
COPY internal/ ./internal/
COPY --from=web-builder /web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/img-lite .

# Stage 3: Minimal Runtime Image (~55MB total, with Google libwebp cwebp + Chinese watermark font)
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
ENV TZ=Asia/Shanghai \
    DATA_DIR=/data \
    LISTEN_ADDR=:80
RUN apt-get update -qq && \
    apt-get install -y --no-install-recommends ca-certificates tzdata webp fonts-wqy-zenhei && \
    rm -rf /var/lib/apt/lists/* && \
    mkdir -p /data
COPY --from=go-builder /out/img-lite /usr/local/bin/img-lite
VOLUME ["/data"]
EXPOSE 80
ENTRYPOINT ["/usr/local/bin/img-lite"]
