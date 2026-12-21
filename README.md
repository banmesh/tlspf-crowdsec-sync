# tlspf crowdsec sync

This script is designed to sync the crowdsec configs to the tlspf honypot container.

## Requirements
- Go 1.27+
- Docker (optional)

## Installation
```bash
git clone https://github.com/banmesh/tlspf-crowdsec-sync.git
cd tlspf-crowdsec-sync
go build -o crowdsec-sync ./cmd/crowdsec-sync
```

## Usage
```bash
./crowdsec-sync
Configuration
```

Copy .env.example to .env and set:
```bash
GIT_REPOSITORY — source repo URL
SYNC_INTERVAL — sync interval (e.g. 5m)
```


### Docker Compose
```
services:
  tlsfp-crowdsec-sync
    image: mp0185/tlsfp-crowdsec-sync
    container_name: tlsfp-crowdsec-sync
    restart: unless-stopped
    user: "1000:1000"
    env_file:
      - .env
    volumes:
      - ./data:/data
    environment:
      TZ: Europe/Vienna
    healthcheck:
      test: ["CMD", "sh", "-c", "test -d /data/repository/.git && test -d /data/synced"]
      interval: 60s
      timeout: 5s
      retries: 3
      start_period: 120s

    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
```
