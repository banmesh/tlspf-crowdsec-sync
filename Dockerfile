# Build stage
FROM golang:1.27.5-alpine AS builder

WORKDIR /build

RUN apk add --no-cache git

COPY go.mod go.sum* ./

RUN go mod download

COPY cmd/ ./cmd/
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /crowdsec-sync \
    ./cmd/crowdsec-sync


# Runtime stage
FROM alpine:3.25.1

RUN apk update && apk upgrade --no-cache && \
    apk add --no-cache \
            ca-certificates \
            git \
            bash \
            tzdata \
            busybox-suid \
            docker-cli \
            && rm -rf /var/cache/apk/*

COPY --from=builder /crowdsec-sync /usr/local/bin/crowdsec-sync

# Set timezone
ENV TZ=UTC

RUN addgroup -S crowdsync && \
    adduser -S -G crowdsync crowdsync && \
    mkdir -p /data/repository /data/synced && \
    chown -R crowdsync:crowdsync /data

WORKDIR /app

USER sync

ENTRYPOINT ["/usr/local/bin/crowdsec-sync"]