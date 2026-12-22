# tlspf crowdsec sync

Synchronises CrowdSec TLS-fingerprinting configuration from a Git repository
into a CrowdSec configuration directory. New YAML files are applied without
overwriting existing ones, protected paths are skipped, and every change is
validated before CrowdSec is reloaded. Optional Gotify / ntfy notifications
report newly applied scenarios and sync failures.

### How it works

Git repo ──▶ /data/synced ──▶ /etc/crowdsec
(staging) (live)

1. **Update** — `git fetch` + `git reset --hard` against `GIT_REPOSITORY`/`GIT_BRANCH`.
2. **Export** — `git archive HEAD` is streamed into a temp dir, then swapped into
   `/data/synced` (atomic rename, `.old` backup on failure).
3. **Apply** — only `*.yaml` / `*.yml` files from `crowdsec/` are copied into
   `/etc/crowdsec`, skipping any path that already exists or matches
   `CROWDSEC_PROTECT_FILE`.
4. **Validate** — `crowdsec -t` runs before and after the apply.
5. **Reload** — `cscli reload` (Docker) or `systemctl reload crowdsec` (systemd).
6. **Rollback** — any failure restores `/data/crowdsec-backup`.
7. **Notify** — optional Gotify / ntfy messages.

### Requirements

- Go 1.27+ (to build from source)
- Docker (optional, for the compose deployment)
- `git` in the runtime container (already in the Dockerfile)

### Build

```bash
go build -o crowdsec-sync ./cmd/crowdsec-sync
## Requirements
- Go 1.27+
- Docker (optional)

## Installation
```bash
git clone https://github.com/banmesh/tlspf-crowdsec-sync.git
cd tlspf-crowdsec-sync
go build -o crowdsec-sync ./cmd/crowdsec-sync
```

### Usage

```bash
./crowdsec-sync
Configuration
```

Copy .env.example to .env and set:

```bash
GIT_REPOSITORY — source repo URL
SYNC_INTERVAL — sync interval (e.g. 5m)
```

### Docker Socket Group needed

#### Docker socket on the host is typically owned by root:docker with permissions 0660. The sync container is running as a non-root user (likely the sync user), and this user is not in the host's docker group, so the kernel rejects access to the socket.

#### Howto add the host's docker group GID via group_add

##### Step 1: Get the docker group GID on the host

```bash
getent group docker | cut -d: -f3
```

##### The output will be a number, common values are 999, 998, 983, etc., depending on the system.

##### Step 2: Change group_add value in docker-compose.yaml

#### Docker Compose

```bash
cp .env.example .env
# edit .env with your paths / notifier settings
docker compose up -d --build
docker compose logs -f
```

```
services:
  tlsfp-crowdsec-sync
    image: mp0185/tlsfp-crowdsec-sync
    container_name: tlsfp-crowdsec-sync
    restart: unless-stopped
    user: "1000:1000"
    group_add:
      - 996 # getent group docker | cut -d: -f3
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

### Configuration

All settings come from environment variables (loaded from .env if present).
See .env.example for the full list.

### Core

| Variable       | Default                                               | Description       |
| -------------- | ----------------------------------------------------- | -----------------|
| GIT_REPOSITORY | https://github.com/banmesh/crowdsec-tlsfp-configs.git | Repo to sync from |
| GIT_BRANCH  | main | Branch to track |
| GIT_WORKDIR | /data/repository | Local clone directory |
| SYNC_DIRECTORY | /data/synced	| Staging directory |
| SYNC_INTERVAL | 5m	| Sync interval (Go duration) |
| SYNC_ON_START	| true| Run a sync immediately on start |

### CrowdSec apply

| Variable	| Default |	Description  |
| -------- | ----- | ----- |
| CROWDSEC_APPLY | false |Master switch — off means staging only |
| CROWDSEC_DIR	| /etc/crowdsec	| Target directory inside the container |
| CROWDSEC_MODE	| systemd |	docker, systemd, or none |
| CROWDSEC_CONTAINER | crowdsec	| Container name (docker mode) |
| CROWDSEC_BACKUP | true | Back up before applying |
| CROWDSEC_BACKUP_DIR | /data/crowdsec-backup | Where the backup goes |
| CROWDSEC_RESTART | true | Reload CrowdSec after applying |
| CROWDSEC_PROTECT_FILE | (empty) | Path to a protect-list file |

### Protect list

A plain text file, one glob per line, # comments allowed. Matching paths are
never copied to /etc/crowdsec, even if they don't exist yet.

```text
# CrowdSec core config — managed by CrowdSec itself

config.yaml
config.yaml.local

# Hub-managed content — cscli hub owns these

parsers/*
scenarios/*
collections/*
acquis.d/*

# Locally tuned profiles

profiles.yaml
dir/* means "everything under dir/".
```

### Notifications

| Variable | Default | Description |
| :---- | ----- | ---- |
| NOTIFY_ON_NEW_SCENARIO | false | Notify when new scenario files are applied |
| NOTIFY_ON_SYNC_ERROR | false | Notify when a sync fails |
| NOTIFIER_TYPE | gotify | gotify or ntfy |

### Gotify

| Variable | Description |
| ---- | ---- | 
| GOTIFY_URL | Base URL, e.g. https://gotify.example.com |
| GOTIFY_TOKEN | App token |
| GOTIFY_PRIORITY|  1–10, default 5 |

### ntfy

| Variable | Description |
| ---- | ---- |
| NTFY_URL | Base URL, default https://ntfy.sh |
| NTFY_TOPIC | Topic name |
| NTFY_AUTH_TOKEN | Optional bearer token |
| NTFY_PRIORITY | 1–5, default 5 |

*If notifications are enabled and a required variable is missing, the binary
exits at startup with a clear error instead of failing silently later.*

### What gets synced

- Yes — *.yaml and *.yml files under the repo's crowdsec/ directory
- No — README.md, LICENSE, .env.example, protect.txt, or anything else non-YAML
- No — any path matching the protect list
- No — any file that already exists in /etc/crowdsec (never overwrites)

### Healthcheck

```bash
docker inspect --format '{{json .State.Health}}' tlsfp-crowdsec-sync
```
The compose healthcheck verifies both /data/repository/.git and /data/synced
exist.

### Logs

```bash
docker compose logs -f tlsfp-crowdsec-sync
```
A successful run looks like:
```text
Starting synchronisation
Checking GitHub for updates...
Repository updated: abc123def456 -> 789fedcba012
Exporting repository contents...
Repository synchronised successfully
Applying new files to CrowdSec...
Using source root: /data/synced/crowdsec
Backed up /etc/crowdsec -> /data/crowdsec-backup
Applied 2 new file(s): [scenarios/tlsfp-foo.yaml scenarios/tlsfp-bar.yaml]
CrowdSec reloaded with new configuration
[Gotify] Notification sent
Synchronisation completed
```
### License

MIT — see [LICENSE](LICENSE).
