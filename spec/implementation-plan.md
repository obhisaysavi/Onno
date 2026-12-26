# Onno — Implementation Plan

## 1. Architecture & Deep Module Map
Onno ships as a single Go binary (`cmd/onno`) with an embedded React/TypeScript/Vite Web UI (`web/` via `embed.FS`). Keep the codebase organized around **8 deep modules with small, stable interfaces**:

| Module | Responsibility | Primary Interface |
| :--- | :--- | :--- |
| `internal/store` | Pure-Go SQLite (`modernc.org/sqlite`) WAL single-writer + reader pools, pre-migration DB backups, schema, FTS5 `trigram` index, retention/GC queries, `audit_log`. | `Store` repository methods (transactional) |
| `internal/blobs` | 4 MiB content-addressed chunk store (local disk + S3-compatible proxy with local LRU cache), streaming SHA-256 verification, disk safety reserve guard. | `BlobStore` (`PutChunk`, `GetChunk`, `DeleteChunk`, `CheckSpace`) |
| `internal/auth` | Argon2id (bounded semaphore), sessions + CSRF, progressive login slowdown, invites, opaque SHA-256 bearer tokens, 10m connect codes, privilege-ceiling folder-grant evaluator. | `AuthService` (`Authenticate`, `AuthorizePath`, `CreateToken`, `RevokeToken`) |
| `internal/drive` | Core file/folder/revision/trash/conflict domain service, chunked resumable upload sessions, access-controlled dedup, hub-side 3-way text auto-merge, conflict matrix, monotonic `changes` + SSE broadcaster, `backup`/`restore`. | `DriveService` (used identically by HTTP API & MCP) |
| `internal/httpapi` | `/api/v1` REST handlers, OpenAPI 3.1 contract (`openapi.yaml`), TLS 3-mode server, per-token rate limiter, safe MIME/preview headers, embedded `web/dist` static server. | `http.Handler` + `Server.Run` |
| `internal/mcp` | MCP Streamable HTTP (`/mcp`) + local stdio bridge (`onno mcp`) exposing 11 tools with prompt-injection warnings, pagination, and byte caps. | `MCPHandler` + `RunStdio` |
| `internal/syncengine` | Shared client engine: local state SQLite, SSE + 60s delta poll, 8-transfer queue, `fsnotify` + 500ms debounce + 10m rescan, selective sync, `.onnoignore`, atomic writes, locked-file backoff, mass-delete guard. | `Engine` (`RunSync`, `ListIgnored`, `Status`, `ReadFile`, `QueueWrite`) |
| `internal/mountfs` | Virtual FS adapters (FUSE3 / loopback NFS / WinFsp) over `syncengine`, bounded 2 GiB LRU read cache, persistent offline writeback queue. | `Mount(ctx, engine, mountpoint)` |
| `web/` | React + TypeScript + Vite SPA implementing **Toast & Ink** (`spec/06-ui-design.md`, `design-inspirations/01-toast-and-ink.html`). | Consumes `/api/v1` + SSE |

---

## 2. Dependency Graph (13 Vertical-Slice Tickets)

```mermaid
flowchart TD
  T01["T-01: Scaffolding, Lint & CI"] --> T02["T-02: Mount & FTS5 Experiment"]
  T01 --> T03["T-03: Backend Auth, Tokens & TLS"]
  T03 --> T04["T-04: Backend Blobs, Uploads, CRUD & S3"]
  T04 --> T05["T-05: Backend History, Merge, Search & Events"]
  T05 --> T06["T-06: Backend MCP (HTTP & Stdio)"]
  T05 --> T07["T-07: Backend Sync Engine & onno sync"]
  T02 --> T08["T-08: Backend Virtual Mount (onno mount)"]
  T07 --> T08
  T03 --> T09["T-09: Frontend Shell, Setup, Auth & Files"]
  T04 --> T09
  T05 --> T09
  T09 --> T10["T-10: Frontend Preview, Editor, Diff, History & Trash"]
  T09 --> T11["T-11: Frontend Devices, Agents, Ignored, Tokens & Settings"]
  T06 --> T11
  T07 --> T11
  T08 --> T12["T-12: Packaging, Services, Upgrade & Docker"]
  T10 --> T12
  T11 --> T12
  T12 --> T13["T-13: E2E Acceptance, Scale & Security Sign-Off"]
```

---

## 3. Tickets

### T-01 — Repo Scaffolding, Linting, Test Harness & CI
- **Type**: Scaffolding
- **Blockers**: None
- **Read first**: `brief.md`, `spec/01-product.md`, `spec/02-architecture.md`, `spec/07-testing.md`
- **Scope**:
  - Initialize Go module (`cmd/onno`, `internal/` package stubs), `web/` React + TypeScript + Vite project, and root `Makefile` / task scripts.
  - Configure `golangci-lint`, `go test -race`, ESLint + `tsc --noEmit`, Playwright E2E harness, OpenAPI 3.1 (`openapi.yaml`) validation hook, and CI licence check (Apache-2.0 compatible only; allow WinFsp FLOSS exception only).
  - Add GitHub Actions CI workflow (Linux/macOS/Windows matrix, `CGO_ENABLED=0` default).
- **Acceptance Criteria**:
  1. `go build ./cmd/onno` compiles a binary returning `onno --version` and `--help`.
  2. `cd web && npm run build` produces `web/dist` embedded cleanly into the Go binary via `embed.FS`.
  3. `golangci-lint run`, `go test -race ./...`, `npm run lint`, `npm run typecheck`, and licence check all pass locally and in CI config.

---

### T-02 — Pre-Build Risk Experiment: Cross-OS Mount, FTS5 Trigram & Unsigned Binary Audit
- **Type**: Spike / Risk Gate (must complete before `T-08`)
- **Blockers**: `T-01`
- **Read first**: `spec/01-product.md` (FR-3, FR-16, FR-17), `spec/02-architecture.md` (§2, §6), `spec/07-testing.md` (§1)
- **Scope**:
  - Build standalone spike in `experiments/mount-gate/` testing Linux FUSE3, macOS loopback NFS (no kext), and Windows WinFsp (`amd64` and `arm64`): mount open, cached/uncached reads, offline uncached error (`EIO`/`ENETDOWN`), offline cached writeback queue, clean unmount across 100 sequential file ops.
  - Record `CGO_ENABLED=0` feasibility per OS, one-command install/elevation steps, and WinFsp FLOSS exception licence check.
  - Run `modernc.org/sqlite` FTS5 `trigram` benchmark on a 50 MiB mixed text/code corpus (UTF-8, code symbols, non-English) and verify index overhead `<= 4x` raw text size.
  - Audit unsigned binary prompts on macOS (Gatekeeper) and Windows (SmartScreen).
  - Write findings and go/no-go decision per OS to `spec/mount-experiment-report.md`; mark any unavailable runner/arch `UNVERIFIED`.
- **Acceptance Criteria**:
  1. `spec/mount-experiment-report.md` exists with reproducible command logs, pass/fail per OS, `CGO_ENABLED=0` verdict, and licence audit.
  2. 100-op mount test passes on every available OS runner (or OS is explicitly downgraded to sync-folder-only and user notified).
  3. FTS5 `trigram` query tests pass (substring, code identifier, non-English) with measured index ratio documented (`<= 4x` or escalated to user).
  4. Any untestable platform/arch (e.g. Windows `arm64`) is explicitly marked `UNVERIFIED` in `state.md`.

---

### T-03 — Backend: Auth, Accounts, Scoped Tokens, TLS & Audit Log
- **Type**: Backend (`internal/store` base, `internal/auth`, `internal/httpapi` auth/TLS/admin)
- **Blockers**: `T-01`
- **Read first**: `spec/02-architecture.md` (§3), `spec/04-api-and-mcp.md` (§1), `spec/05-security.md` (§1–§4, §6), `spec/07-testing.md` (§2, §4)
- **Scope**:
  - Pure-Go SQLite (`modernc.org/sqlite`) WAL store with single-writer pool (`MaxOpenConns(1)`), reader pool, hub `instance_id`, and automatic timestamped pre-migration backup on startup.
  - First-run one-time setup code printed to stdout; `POST /api/v1/setup`, login/logout/change-password (invalidating other sessions), Argon2id (`64 MiB`, `3`, `4`) gated by bounded concurrency semaphore (default `2`), progressive login slowdown (`1s->30s` after 5 failures).
  - 7-day single-use member invites, `onno admin reset-password`, `HttpOnly; SameSite=Lax` sessions (`Secure` on HTTPS/trusted proxy) + CSRF header check.
  - Opaque `onno_...` bearer tokens (SHA-256 hashed, shown once, never logged), folder grants with privilege ceiling, immediate revocation, 10-minute single-use `onno connect` codes, rate limiting (`600 reads/min`, `120 writes/min` for agent/API; unlimited req/min for device tokens), append-only `audit_log`, `/api/v1/health`, `/api/v1/admin/settings`.
  - TLS 3 modes (ACME auto-TLS, `--behind-proxy --trusted-proxies`, self-signed reusing private key across renewals) + plaintext non-loopback refusal unless `--allow-insecure-http`.
- **Acceptance Criteria**:
  1. Setup rejects wrong/missing code; admin account created with valid code; invite works once and expires after 7d.
  2. Token privilege ceiling enforced: revoking user grant or disabling user immediately blocks token (`401`/`403`).
  3. Progressive slowdown, Argon2id semaphore, CSRF check, rate limiter (`429`), connect-code 10m expiry/single-use, and TLS key-reuse/plaintext-refusal all proven by automated tests.
  4. Log scan proves zero passwords, tokens, or connect codes appear in hub logs or `audit_log`; OpenAPI validation passes for all implemented endpoints.

---

### T-04 — Backend: Content-Addressed Blobs, Chunked Uploads, File CRUD & S3 Backend
- **Type**: Backend (`internal/blobs`, `internal/drive` core, `internal/httpapi` files/uploads, CLI scripting)
- **Blockers**: `T-03`
- **Read first**: `spec/02-architecture.md` (§4), `spec/03-sync-and-conflicts.md` (§4), `spec/04-api-and-mcp.md` (§1.1, §3), `spec/05-security.md` (§5), `spec/07-testing.md` (§2–§4)
- **Scope**:
  - 4 MiB content-addressed chunk store (`blobs/<2-hex>/<sha256>`) with streaming SHA-256 verification and disk safety reserve guard (`clamp(5%, 1 GiB, 10 GiB)` returning `507`).
  - S3-compatible proxy backend (path-style & virtual-host, per-chunk SHA-256 verify, configurable 2 GiB local LRU cache, no presigned URLs).
  - Resumable chunked uploads (`POST /uploads`, `PUT /uploads/:id/chunks/:index`, idempotent `POST /uploads/:id/commit`, 24h expiry) with access-controlled deduplication (skip chunk only if caller can read a live revision referencing it; no chunk-by-hash read endpoint).
  - File/folder CRUD (`entries`, `files/meta`, `PATCH files/meta`, streaming `files/content` with HTTP `Range`, `nosniff`, and `attachment` for HTML/SVG/non-inline types, `folders`, `move` requiring write on both source & dest, `DELETE` soft-delete to trash).
  - Unicode NFC normalization, case-preserving case-insensitive uniqueness, cross-OS invalid filename rejection (`400`).
  - CLI scripting commands: `onno ls`, `onno get`, `onno put`, `onno mv`, `onno rm` (honouring `ONNO_TOKEN` / `ONNO_URL`).
- **Acceptance Criteria**:
  1. Interrupted multi-chunk upload resumes and commits idempotently; dedup oracle test proves User B cannot skip uploading User A's private chunk.
  2. `GET /api/v1/files/content` supports `Range`, sends `X-Content-Type-Options: nosniff`, and forces `Content-Disposition: attachment` on `.html` and `.svg`.
  3. Full storage/upload/download/corruption-detection suite passes against local disk **and** a maintained S3 server (Garage or SeaweedFS).
  4. CLI `onno put/ls/get/mv/rm` proven end-to-end against live hub with non-zero exit codes on errors/conflicts.

---

### T-05 — Backend: History, Trash, Conflicts, 3-Way Auto-Merge, Search & Events
- **Type**: Backend (`internal/drive` merge/history/search/events, `internal/store` FTS5/GC/backup, CLI)
- **Blockers**: `T-04`
- **Read first**: `spec/02-architecture.md` (§5, §6), `spec/03-sync-and-conflicts.md` (§1, §5–§7), `spec/04-api-and-mcp.md` (§1.1, §3), `spec/07-testing.md` (§2–§4)
- **Scope**:
  - 90-day version history (`GET /files/history`, `POST /files/restore`), trash (`GET /trash`, admin-session-only `DELETE /trash/:entry_id` & `POST /trash/empty`).
  - Hub-side 3-way text auto-merge (`sync`/`mount` `client_mode` only, valid UTF-8, `<= 5 MiB`, non-excluded extensions, preserving `LF`/`CRLF` & BOM, keeping both pre-merge revisions) and full conflict matrix (conflict copy naming with `-2`/`-3` collision avoidance, `entries.is_conflict`, `409 Conflict` + `<= 64 KiB` diff for API/Web/MCP stale writes, `GET /conflicts`, `POST /conflicts/:entry_id/resolve`).
  - Async FTS5 `trigram` indexer (all filenames sync; valid UTF-8 `<= 10 MiB` content async) + `/api/v1/search` applying folder permissions **before** `LIMIT`.
  - Monotonic `changes` log (90d), `/api/v1/changes` delta poll (`410 Gone` on `instance_id` mismatch or expired `since`), SSE `/api/v1/events` (`resync_required`, immediate close on token revoke/expiry).
  - Mark-and-sweep GC (24h grace + in-transaction recheck; live revisions never pruned), `onno backup <dest>` (pauses GC, SQLite `VACUUM INTO` + blobs), `onno restore <src>` (verifies all hashes, rotates `instance_id`).
  - CLI: `onno search`, `onno history`, `onno restore-file`, `onno resolve`.
- **Acceptance Criteria**:
  1. Unit + integration tests prove every row of the Conflict Resolution Matrix (`spec/03` §6) and 3-way merge eligibility/CRLF/BOM rules.
  2. Search permission test proves zero count leakage or short pages when restricted files match a query.
  3. GC race test proves concurrent upload referencing a marked chunk is never deleted; `onno backup` + `onno restore` passes for local disk and S3, rejects corrupted backup, and forces client `resync_required` via `instance_id` rotation.
  4. Permanent trash delete returns `403` for all bearer tokens and succeeds only for `admin` web session.

---

### T-06 — Backend: MCP Server (Streamable HTTP & Stdio Bridge)
- **Type**: Backend (`internal/mcp`, `onno mcp`)
- **Blockers**: `T-05`
- **Read first**: `spec/01-product.md` (Scenario 1, 3), `spec/04-api-and-mcp.md` (§2), `spec/05-security.md` (§3, §5), `spec/07-testing.md` (§4)
- **Scope**:
  - Implement MCP Streamable HTTP endpoint (`POST/GET /mcp`, Bearer auth) and local `onno mcp` stdio bridge (using OS keychain / `0600` config / `ONNO_TOKEN` + pinned TLS key).
  - Implement all 11 tools: `list_dir`, `read_file`, `write_file`, `patch_file`, `move_file`, `delete_file`, `search_files`, `file_history`, `restore_version`, `list_conflicts`, `resolve_conflict`.
  - Enforce prompt-injection untrusted-data warning in every tool description, `256 KiB` read/response cap, `4 MiB` write/patch cap, binary guard (`<= 1 MiB` explicit base64 only), exact-once match in `patch_file`, pagination (`50`/`100`), and immediate stream termination on token revoke/expiry.
- **Acceptance Criteria**:
  1. All 11 tools pass happy-path, 409 conflict, pagination, byte-cap, and folder-scope denial tests over **both** Streamable HTTP and `onno mcp` stdio.
  2. Real MCP client connects with a 1-hour folder-scoped token (`/jobs/run-42`), reads/writes inside scope, is denied outside scope, and loses access when expired/revoked.
  3. Automated check confirms every tool description includes the untrusted-data prompt-injection warning.

---

### T-07 — Backend: Shared Sync Engine & `onno sync` Desktop Daemon
- **Type**: Backend / Client (`internal/syncengine`, CLI client commands)
- **Blockers**: `T-05`
- **Read first**: `spec/01-product.md` (FR-1, FR-2, FR-5, Scenario 2, 4), `spec/02-architecture.md` (§7), `spec/03-sync-and-conflicts.md` (§1–§4, §7), `spec/05-security.md` (§3, §4), `spec/07-testing.md` (§3)
- **Scope**:
  - `onno connect <url> --code <code> [--pin <sha256>]` exchanging 10m code for device token stored in OS keychain (`0600` fallback on headless Linux) with pinned hub public key.
  - Shared `syncengine`: local SQLite state DB, SSE + 60s delta poll, `instance_id`/cursor rescan trigger, max 8 concurrent transfers, atomic temp-file-then-rename downloads.
  - `onno sync` daemon: `fsnotify` + 500ms stability debounce + startup & 10m full rescans, per-device selective sync allowlist (`onno sync folders list|add|remove`, zero placeholder files), `.onnoignore` + default ignores + opt-in override (`onno ignored`, `onno status`).
  - Cross-OS resilience: NFC normalization, Linux case-collision conflict copy, invalid filename skip with visible reason, symlink ignore warning, `+x` bit sync, empty directories, locked-file exponential backoff (`2s->60s`, warning at 5m), and all 4 triggers of the mass-delete guard.
- **Acceptance Criteria**:
  1. Two live `onno sync` clients propagate a `<= 100 KiB` file edit on loopback/LAN in `<= 5 seconds`.
  2. Offline edits by two clients auto-merge when non-overlapping and keep both copies when overlapping, with zero silent data loss.
  3. Integration tests prove selective sync (zero placeholders), `.onnoignore` visibility, symlink skip, atomic crash recovery, locked-file retry, `instance_id` rescan, and all 4 mass-delete guard triggers (including no false pause on 1-of-3 delete).

---

### T-08 — Backend: Virtual Drive Mount (`onno mount` / `onno unmount`)
- **Type**: Backend / Client (`internal/mountfs`)
- **Blockers**: `T-02`, `T-07`
- **Read first**: `spec/01-product.md` (FR-3, FR-4), `spec/02-architecture.md` (§2, §7), `spec/03-sync-and-conflicts.md` (§3), `spec/mount-experiment-report.md`, `spec/07-testing.md` (§3)
- **Scope**:
  - Implement virtual filesystem adapters backed by `internal/syncengine` for every OS that passed `T-02` (Linux FUSE3, macOS loopback NFS, Windows WinFsp).
  - Bounded local LRU read cache (default `2 GiB`, configurable) and persistent offline writeback queue guarded by local disk reserve (`ENOSPC` / clear error before breaching reserve).
  - `onno mount <mountpoint>` and `onno unmount` commands; mount writes follow hub-side 3-way merge / conflict-copy rules.
- **Acceptance Criteria**:
  1. Real drive mounts on each verified OS, lists/reads unsynced cloud folders on demand, streams large files without exceeding `256 MiB` RSS, and unmounts cleanly.
  2. While hub is unreachable, reading an uncached file returns a clear error (`EIO`/`ENETDOWN`), while editing a cached file persists in the writeback queue and syncs cleanly on reconnect.
  3. Any OS/arch unavailable for testing is explicitly documented as `UNVERIFIED` (or sync-folder-only per `T-02`).

---

### T-09 — Frontend: Toast & Ink Design System, First-Run Setup, Auth & Files Browser
- **Type**: Frontend (`web/`)
- **Blockers**: `T-03`, `T-04`, `T-05`
- **Read first**: `spec/06-ui-design.md`, `design-inspirations/01-toast-and-ink.html`, `spec/01-product.md` (FR-11, FR-13, FR-14), `spec/07-testing.md` (§5)
- **Scope**:
  - Implement **Toast & Ink** CSS tokens (light + dark + system persistence), self-hosted WOFF2 fonts (`Fraunces`, `Plus Jakarta Sans`, `JetBrains Mono`), inline cat-in-toast SVG brand mark + custom empty-state SVGs, and `lucide-react` icons.
  - Responsive app shell: desktop `248px` sidebar + sticky topbar, `390px` phone topbar + bottom nav bar (`Files`, `Search`, `Devices`, `More`).
  - Screens: **First-Run Setup** (setup code + admin account), **Sign-In / Invite Acceptance**, and **Files Browser** (breadcrumbs, selective-sync badge, drag-drop & button chunked resumable upload tray with pause/resume/disk-reserve errors, FTS5 filename+content search, conflict & `.onnoignore` rows, Human vs dashed Agent stamps, keyboard navigation, and all 7 UI states: `synced`, `syncing`, `offline`, `conflict`, `empty`, `loading`, `error`).
- **Acceptance Criteria**:
  1. Playwright E2E passes against live hub on Desktop (`1440×900`) and Phone (`390×844`) in Light & Dark themes for setup, login, folder browsing, search, and chunked upload.
  2. Automated `axe-core` WCAG 2.1 AA check reports `0` contrast or landmark violations; keyboard-only navigation works across nav, search (`⌘K`/`/`), and file rows.
  3. Fresh-agent visual review confirms parity with `spec/06-ui-design.md` and `design-inspirations/01-toast-and-ink.html` (screenshots attached to `state.md`).

---

### T-10 — Frontend: File Preview, Text Editor, 409 Diff, History & Trash
- **Type**: Frontend (`web/`)
- **Blockers**: `T-09`
- **Read first**: `spec/06-ui-design.md` (§8.3–§8.5), `design-inspirations/01-toast-and-ink.html`, `spec/01-product.md` (FR-8, FR-10, FR-12, Scenario 5, 6), `spec/05-security.md` (§5), `spec/07-testing.md` (§5)
- **Scope**:
  - **File Preview**: Sanitized Markdown, code/text with line numbers, safe images/audio/video, bundled PDF.js (scripts disabled), **HTML & SVG source-only preview** with safety notice + attachment download, download-only binary/Office card, and right/stacked details + recent history drawer.
  - **Text Editor & Conflict Resolution**: Inline edit/save (`⌘S`), `409 Conflict` diff view (`Keep mine` / `Use latest` / `Save as copy`), and unresolved conflict banner (`Compare diff` / `Mark resolved`).
  - **Version History & Restore**: 90-day timeline with Human/Agent stamps, preview/compare, non-destructive restore modal.
  - **Trash**: Deleted items with actor attribution, 90d countdown, restore (with `target_path` prompt on `409`), and admin-only permanent delete / empty trash confirmation.
- **Acceptance Criteria**:
  1. Playwright proves Scenario 6 (edit an agent-authored Markdown report on `390×844` phone viewport and save cleanly) and Scenario 5 (restore agent-overwritten/deleted file from History & Trash).
  2. XSS test proves `<script>` in Markdown, `.html`, and `.svg` files never executes; HTML/SVG render as escaped source text only.
  3. Stale save triggers `409` diff UI cleanly; `axe-core` passes in Light & Dark modes.

---

### T-11 — Frontend: Devices & Agents, Selective Sync, Ignored View, Tokens & Settings
- **Type**: Frontend (`web/`)
- **Blockers**: `T-06`, `T-07`, `T-09`
- **Read first**: `spec/06-ui-design.md` (§8.6–§8.9), `spec/01-product.md` (FR-2, FR-5, FR-11, FR-15), `spec/05-security.md` (§2, §3)
- **Scope**:
  - **Devices & Agents**: Live device list with per-device selective sync folder tree, `Connect device` modal (`onno connect` command + 10m countdown), connected MCP agents list, `Connect MCP agent` modal (folder scope, read/write, expiry, ready-to-paste stdio & Streamable HTTP JSON snippets + one-time token reveal).
  - **Ignored Files View**: `.onnoignore` editor, default ignore rules list, ignored paths with plain-language reasons, and per-folder `.git`/`node_modules` opt-in with explicit warning modal.
  - **Access Tokens**: Token CRUD (label, person/agent, folder scope, read/write, expiry), one-time reveal banner, immediate revoke.
  - **Settings**: Theme switcher, account/password change, admin hub storage/disk-reserve/retention/file-size-cap controls, single-use member invite link generator, and honest eventual-sync/no-locking note.
- **Acceptance Criteria**:
  1. Playwright E2E proves creating a 10m connect code, toggling selective sync folders, opting in an ignored folder via warning modal, creating/revoking a folder-scoped token, generating an invite link, and changing retention/theme settings.
  2. One-time token reveal disappears on navigation/reload and never leaks into DOM/console logs.
  3. `axe-core` and Desktop/Phone Light/Dark visual checks pass.

---

### T-12 — Packaging, Installers, OS Services, Upgrade/Uninstall & Docker
- **Type**: Packaging & Ops
- **Blockers**: `T-08`, `T-10`, `T-11`
- **Read first**: `spec/01-product.md` (FR-16, FR-17), `spec/02-architecture.md` (§7), `spec/mount-experiment-report.md`, `spec/07-testing.md` (§5)
- **Scope**:
  - Cross-OS release build pipeline: Windows (`amd64`, `arm64`), macOS (`arm64`, `amd64`), Linux (`amd64`, `arm64`), and multi-arch Docker image (`linux/amd64`, `linux/arm64`) with embedded Web UI.
  - One-command installers per OS verifying SHA-256 checksums and bundling/auto-installing mount dependencies where licences allow.
  - Auto-start service registration across reboot: `onno hub install-service`, `onno connect` sync service, `onno mount --install-service` (systemd, LaunchAgent/LaunchDaemon, Windows Service/Task).
  - Built-in `onno upgrade` (SHA-256 verified) and `onno uninstall [--purge-data]` (stops services, unmounts, preserves data by default).
  - Honest Gatekeeper (macOS) and SmartScreen (Windows) documentation in `docs/install.md`.
  - **One-way door**: Build and verify packages locally/CI only — **do not publish** without explicit user approval.
- **Acceptance Criteria**:
  1. Local/CI artifacts build with matching `SHA256SUMS`; install script rejects tampered checksum.
  2. Service install, start, stop, `onno upgrade`, and `onno uninstall` (preserving data without `--purge-data`) verified on available OS runners; unavailable targets marked `UNVERIFIED`.
  3. Multi-arch Docker image runs hub, passes `/api/v1/health`, and serves embedded Web UI.

---

### T-13 — End-to-End Acceptance, Scale Envelope & Security Hardening Sign-Off
- **Type**: Verification & Sign-Off
- **Blockers**: `T-12`
- **Read first**: `spec/01-product.md` (§2), `spec/02-architecture.md` (§8), `spec/05-security.md`, `spec/07-testing.md` (§4, §5)
- **Scope**:
  - Run all **6 Acceptance Scenarios** from `spec/01-product.md` end-to-end using real binaries, real MCP clients, real mounted/synced folders, and real Playwright browser sessions.
  - Run **Scale Envelope** benchmark on constrained 2 vCPU / 2 GB RAM container/host: 100,000 files, 50 concurrent devices/agents, 20 ops/s mixed workload -> verify p95 API/search `< 500 ms`, `0` `SQLITE_BUSY`, `0` OOM.
  - Run **10 GiB** single-file streaming upload/download test asserting hub & client RSS `<= 256 MiB`.
  - Run full security checklist (`spec/07` §4), OpenAPI conformance, CI licence check, and compile final readiness report with explicit list of any `UNVERIFIED` targets.
- **Acceptance Criteria**:
  1. All 6 acceptance scenarios pass end-to-end with attached command logs, MCP transcripts, and UI screenshots.
  2. Scale, 10 GiB RSS, and `<= 5s` LAN propagation benchmarks meet or beat every target in `spec/07-testing.md` §5 (zero weakened targets).
  3. Independent fresh-agent review signs off on `state.md` before any merge to `main` or release publish prompt to user.
