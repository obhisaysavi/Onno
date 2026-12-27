# Onno

**Self-hosted shared file drive for humans and AI agents** — single static Go binary (`CGO_ENABLED=0`), embedded React Web UI, SQLite WAL + content-addressed blob storage (local disk or S3), folder-scoped MCP server, desktop sync, and virtual drive mounting.

Licensed under **Apache-2.0**.

---

## Key Capabilities

- **Single Binary & Zero External DB**: Go `1.24.2` static binary with embedded Web UI (`web/dist`), pure-Go SQLite (`modernc.org/sqlite`) in WAL mode, and SHA-256 content-addressed chunked storage (local filesystem or S3-compatible backend).
- **Zero-Loss Sync & Conflict Safety**:
  - 3-way line auto-merge for non-overlapping text edits, automatic `.conflict-<actor>-<ts>` preservation on overlaps or binary edits, full revision history, and trash restore.
  - Optimistic concurrency (`expected_revision`) with unified diff on `409 Conflict`, atomic folder-empty checks, and 4 mass-delete safety guards.
- **Two Desktop Access Modes**:
  - `onno sync` — bidirectional local folder sync with selective sync, `.onnoignore`, and real-time SSE updates.
  - `onno mount` — on-demand virtual drive with 2 GiB LRU cache, persistent offline writeback queue, and `<= 256 MiB` streaming OS RSS:
    - **Windows**: WinFsp (`cgofuse` nocgo, `CGO_ENABLED=0`)
    - **Linux**: FUSE3 (`/dev/fuse` + `fusermount3`, `go-fuse/v2`, `CGO_ENABLED=0`)
    - **macOS**: Loopback NFSv3 (`/sbin/mount_nfs`, `willscott/go-nfs`, zero kext, `CGO_ENABLED=0`)
- **First-Class AI Agent Access (MCP)**:
  - Streamable HTTP (`/mcp`) and local stdio bridge (`onno mcp`) exposing 11 folder-scoped file tools (`list_dir`, `read_file`, `write_file`, `patch_file`, `move_file`, `delete_file`, `search_files`, `file_history`, `restore_version`, `list_conflicts`, `resolve_conflict`) with strict permission enforcement, size caps, and prompt-injection warnings.
- **Secure by Default**:
  - Self-signed TLS on `:8443` with SPKI SHA-256 pinning (`--pin`) for LAN setups, automatic Let's Encrypt TLS (`--domain` with TLS-ALPN-01 + HTTP-01), or `--behind-proxy` behind Caddy/Nginx/Traefik.
  - Native OS keychain storage (Windows Credential Manager, macOS Keychain, Linux `secret-tool`) with `0600` file fallback.
  - Self-hosted fonts (zero external CDN requests), strict CSRF, rate limiting, and WCAG 2.1 AA Web UI.

---

## Quick Start

### 1. Run the Hub with Docker (Self-Signed TLS by Default)

```bash
docker build -t onno:local .
docker run -d --name onno-hub \
  -p 8443:8443 \
  -v onno-data:/data \
  onno:local

# View the one-time setup code and SPKI TLS fingerprint:
docker logs onno-hub
```

Open `https://<your-host>:8443`, enter the one-time setup code to create the admin account, and start uploading files.

> Running behind a TLS-terminating reverse proxy? See [docs/install.md](docs/install.md) for Caddy/Nginx/Traefik flags (`--behind-proxy --allow-insecure-http`).

### 2. Build & Run from Source

**Prerequisites**: Go `1.24.2+`, Node.js `22+` (for building the embedded Web UI).

```bash
# 1. Build the embedded Web UI
cd web
npm ci
npm run build
cd ..

# 2. Build static binary (CGO_ENABLED=0)
CGO_ENABLED=0 go build -o bin/onno ./cmd/onno

# 3. Start the hub (self-signed TLS on :8443)
./bin/onno hub --listen 0.0.0.0:8443 --data-dir ./onno-data
```

### 3. Connect a Second Device

In the Web UI, open **Devices & Agents → Connect device** to generate a single-use connect code (and copy the hub's LAN URL + TLS `--pin` fingerprint):

```bash
onno connect https://192.168.1.50:8443 \
  --code <CONNECT_CODE> \
  --pin <SPKI_SHA256_HEX>

# Option A: Bidirectional local folder sync
onno sync

# Option B: On-demand virtual drive mount
onno mount O:            # Windows (requires WinFsp)
onno mount ~/OnnoDrive   # Linux (FUSE3) or macOS (loopback NFSv3)
```

### 4. Connect an AI Agent (MCP)

In the Web UI, open **Devices & Agents → Connect MCP agent**, choose a folder scope (e.g. `/projects`) and expiry, and either:
- Point your MCP client at `https://<hub>:8443/mcp` with `Authorization: Bearer <token>`, or
- Use the local stdio bridge:

```bash
onno mcp --hub https://192.168.1.50:8443 --pin <SPKI_SHA256_HEX>
```

---

## Repository Layout

```text
cmd/onno/            CLI entrypoint (hub, connect, sync, mount, unmount, mcp, put/get/ls/mv/rm, upgrade, uninstall, healthcheck)
internal/
  auth/              Users, sessions, invites, scoped tokens, connect codes, Argon2id, audit log
  blobs/             Content-addressed 4 MiB chunk store (local disk & pure-Go SigV4 S3 + LRU cache)
  drive/             Files/folders CRUD, chunked uploads, 3-way merge, conflicts, history, trash, async FTS5 indexer, SSE events
  httpapi/           REST API (/api/v1/*), TLS modes (auto/self-signed/proxy), CSRF, rate limiting, embedded SPA serving
  keychain/          Native OS keychain (Win32 advapi32, macOS security, Linux secret-tool) + 0600 fallback
  mcp/               MCP Streamable HTTP (/mcp) & stdio bridge (11 folder-scoped tools)
  mountfs/           VirtualDrive (2 GiB LRU cache, offline writeback) + OS drivers (WinFsp, FUSE3, loopback NFSv3)
  service/           OS service installers (systemd, launchd, Windows Task Scheduler)
  store/             SQLite WAL schema, migrations (v1-v4), FTS5 trigram index, backup/restore
  syncengine/        Shared HubClient, fsnotify watcher, reconciliation, selective sync, .onnoignore, mass-delete guard
  updater/           SHA-256 verified atomic self-upgrade
web/                 React + TypeScript + Vite SPA ("Toast & Ink" design system, Playwright E2E + axe-core)
scripts/             OpenAPI 3.1 + route-parity validator (check-openapi.mjs) and Apache-2.0 licence gate (check-licenses.mjs)
docs/                Installation, reverse-proxy, and service lifecycle guides
spec/                Product, architecture, sync/mount, MCP, UI design specs, and readiness report
openapi.yaml         OpenAPI 3.1 specification for all /api/v1/* routes
```

---

## Development & Testing

### Common Commands

```bash
# Run Go unit & integration tests
go test -p 1 ./cmd/... ./internal/... ./web ./tests/...

# Run Go race detector (Linux/macOS, or Windows with gcc + WinFsp headers)
go test -race -p 1 ./cmd/... ./internal/... ./web ./tests/...

# Run Go linter
golangci-lint run ./cmd/... ./internal/... ./web ./tests/...

# Validate OpenAPI 3.1 schema + 100% server route parity
node scripts/check-openapi.mjs

# Verify Apache-2.0 clean-room licence compliance (Go + npm)
node scripts/check-licenses.mjs

# Web lint, typecheck, build, and Playwright E2E + WCAG 2.1 AA (axe-core)
cd web
npm run lint
npm run typecheck
npm run build
npm run test:e2e
```

### Opt-In Live & Scale Tests

- **Live Windows WinFsp 10 GiB streaming + OS RSS (`<= 256 MiB`)**:
  ```powershell
  $env:ONNO_RUN_WINFSP_10GB = "1"
  go test -v -count=1 -timeout 20m -run TestWinFspLive10GBStreamingThroughDriveLetter ./internal/mountfs
  ```
- **Live Linux FUSE3 mount test** (requires `/dev/fuse` + `fusermount3`):
  ```bash
  go test -v -count=1 -run TestLinuxFUSE3LiveMountOperations ./internal/mountfs
  ```
- **100k-file / 50-client scale & 10 GiB streaming E2E benchmarks**:
  ```bash
  ONNO_RUN_SCALE=1 go test -v -count=1 -timeout 20m ./tests/e2e
  ONNO_RUN_10GIB=1 go test -v -count=1 -timeout 20m ./tests/e2e
  ```

---

## Verification & Platform Status

We track verified vs. unverified targets transparently in [state.md](state.md) and [spec/readiness-report.md](spec/readiness-report.md):

| Target | Status | Notes |
| :--- | :--- | :--- |
| **Core Hub, Sync, MCP, Web UI, OpenAPI 3.1** | **Verified** | Full Go suite, Linux `golang:1.24` `-race` (0 data races), `golangci-lint` (0 issues), 6/6 Playwright + `axe-core` WCAG 2.1 AA, 43/43 OpenAPI routes. |
| **Windows WinFsp Mount (`amd64`)** | **Verified** | Live `O:\` mount (PowerShell, Explorer `Shell.Application CopyHere`, `robocopy`, `vim.exe`, offline/reconnect) + 10 GiB streaming (`147.50 MiB <= 256 MiB` peak OS RSS). |
| **Linux FUSE3 Mount (`amd64`)** | **Verified** | Live `/dev/fuse` + `fusermount3` mount on WSL2 `Ubuntu-22.04` (CRUD, `cp`/`cat`/`ls`, offline uncached `EIO`, offline write + reconnect flush). |
| **Docker Self-Signed TLS Container** | **Verified** | Live `docker build` + `docker run` on `:8443` with loopback healthcheck. |
| **macOS Loopback NFSv3 Mount** | **UNVERIFIED** (live mount) | Implemented & cross-compiled (`darwin/arm64`, 0 lint issues); 300 MiB O(1) range-streaming verified at `119.71 MiB` peak OS RSS; live `/sbin/mount_nfs` queued in CI `macos-nfs-mount` job. |
| **Windows/Linux `arm64`, Live S3 (Garage/SeaweedFS), 2 vCPU/2 GB cgroup** | **UNVERIFIED** | Cross-builds and in-process S3/host scale benchmarks pass; live hardware/container runs pending. |

---

## Licence

- **Onno** is licensed under the **Apache License 2.0** (see [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md)).
- Clean-room implementation: zero GPL/AGPL dependencies, with the sole documented exception of the Windows WinFsp runtime used under its FLOSS exception for `onno mount`.
