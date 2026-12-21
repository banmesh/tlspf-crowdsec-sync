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
