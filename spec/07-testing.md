# 07 — Testing & Verification Specification

## 1. Mandatory Pre-Build Experiment Gate
Before implementing the main application, execute and document a time-boxed spike (max **3 engineering days**) covering three hard risks:

1. **Cross-OS `onno mount` experiment** (Linux FUSE3, macOS loopback NFS with no kext, Windows WinFsp on `amd64` and `arm64`):
   - Verify one-command install steps (including bundling or auto-installing dependencies where licences allow), admin/elevation requirements, and offline behaviour (uncached read returns clear error; offline write to cached file persists and syncs on reconnect).
   - Verify whether each OS mount adapter compiles with `CGO_ENABLED=0` and report if any OS requires CGO.
   - Verify WinFsp licence compliance under its FLOSS exception with Apache-2.0.
   - **Pass/fail gate**: Pass = mount opens, reads cached/uncached files, handles offline uncached error + cached writeback, and cleanly unmounts with no kernel panic or hang across 100 sequential file ops. If an OS fails, ship sync-folder-only on that OS, document clearly, and report to the user before proceeding. Any platform/arch without an available test runner (e.g. Windows `arm64`) is marked **`UNVERIFIED`** and reported to the user.
2. **Pure-Go SQLite FTS5 `trigram` check**:
   - Verify `modernc.org/sqlite` supports FTS5 with the `trigram` tokenizer out of the box (partial words, code symbols, non-English UTF-8).
   - Measure index size overhead on a realistic 50 MiB mixed text/code corpus; pass threshold is **`<= 4x` raw text size** (report to user if exceeded).
3. **Unsigned binary OS prompt audit**:
   - Run unsigned release binaries on macOS (Gatekeeper) and Windows (SmartScreen), record exact prompts, and document honest user workarounds.

## 2. Unit & Property-Based Tests
- **3-way merge engine**:
  - Non-overlapping edits from sync/mount clients auto-merge cleanly; both pre-merge revisions remain in history.
  - Overlapping edits, missing ancestor, binary/NUL bytes, `> 5 MiB`, and excluded extensions (`.json`, `.yaml`, `.yml`, `.toml`, `.xml`, `.csv`, `.lock`, `.ipynb`, `.svg`) produce conflict copies instead of merging.
  - Original `LF`/`CRLF` line endings and UTF-8 BOM are preserved byte-for-byte.
- **Path & naming rules**:
  - Unicode NFC normalization across NFD/NFC inputs.
  - Cross-OS invalid names (`CON`, `NUL`, `COM1`, trailing `.`/space, `: * ? " < > | \`, control chars) rejected with `400` in API and skipped with visible reason in sync.
  - Conflict copy naming is OS-safe and appends `-2`, `-3` without overwriting existing conflict files.
  - `.onnoignore` matching, default ignores (`.DS_Store`, `Thumbs.db`, `*.tmp`, `~$*`, `.git`, `node_modules`), and per-folder opt-in override for `.git`/`node_modules`.
- **Authorization & invariants**:
  - Token permissions never exceed owner's current grants; revoking owner access immediately blocks token.
  - Move requires `write` on both source and destination.
  - Permanent delete / empty trash rejected for all tokens; succeeds only for `admin` web session.
  - Search applies permission filters **before** `LIMIT` (no count leakage or short pages).

## 3. Integration & Sync Matrix Tests
Run automated multi-client integration tests against a live hub:
- **Conflict matrix**:
  - Delete vs. Edit (edit wins), Rename vs. Edit (edit applied at new path), Rename vs. Rename (keep both at target paths; second flagged in `list_conflicts`), Folder delete vs. child add/edit (keep folder & children), Linux case collision (second uploaded as conflict copy).
  - Conflict flag persists across edits to a conflict entry and clears when resolved via Web UI, CLI (`onno resolve`), MCP (`resolve_conflict`), move, or delete.
- **Filesystem semantics & resilience**:
  - Selective sync allowlist materializes only selected folders, creates zero placeholder files, and keeps unselected folders accessible via mount, Web UI, CLI, and MCP.
  - Mount offline behaviour: reading uncached files while offline returns a clear error; offline writes to cached files persist in writeback queue and sync on reconnect; writeback queue returns `ENOSPC` / clear error before breaching local disk reserve.
  - Symlinks ignored with warning (never followed out of sync root).
  - Executable bit (`+x`) synced across Linux/macOS and preserved as metadata on Windows.
  - Empty directories synced as first-class entries.
  - Atomic temp-file-then-rename verified against mid-download crash (no partial/corrupt target file).
  - Mass-delete guard triggers, pauses deletes, and resumes/aborts per user choice on: (a) `> 50` local deletes, (b) `>= 10` deletes that are also `> 25%` of a synced folder (while allowing deleting 1 file in a 3-file folder without false pause), (c) missing or unreadable sync root (any count), and (d) deleting every file in a synced folder with `>= 2` files at once.
  - Locked/open local files retry with exponential backoff (`2s -> 60s` cap), surface warning after `5 min`, and are never discarded.
  - Missed `fsnotify` events recovered by 60s delta poll (`GET /api/v1/changes`), startup rescan, and 10-minute full local rescan.
  - Hub `instance_id` rotation or expired `since` cursor (`> 90 days`) emits `resync_required` / `410 Gone` and forces full client rescan.
- **Chunked uploads, storage & S3**:
  - Resumable chunked upload interrupted mid-transfer completes cleanly on retry.
  - `POST /uploads/:id/commit` is idempotent on network retry; `force_conflict_copy=true` works on writes and is rejected on move/delete/restore.
  - Abandoned uploads expire after 24h and release chunks to GC.
  - Low-disk-space guard refuses writes (`507` / `ENOSPC`) when free space drops below `clamp(5% of disk, 1 GiB, 10 GiB)`.
  - **S3 backend**: Run full storage/upload/download/GC suite against a maintained S3 server (**Garage** or **SeaweedFS**, not archived MinIO), including SHA-256 corruption detection on corrupted S3 object reads and S3 local LRU cache eviction bounds.
- **GC, search, backup & restore**:
  - 24-hour GC grace window enforced; current live revisions older than 90 days are never pruned.
  - GC rechecks chunk references inside the write transaction before deleting; concurrent upload referencing a marked chunk is never deleted.
  - Async FTS5 indexer skips binary files and UTF-8 files `> 10 MiB` for content while still indexing their filenames.
  - `onno backup` pauses GC and captures both SQLite DB and blob bytes (tested for both local disk and S3).
  - `onno restore` verifies every chunk/file hash, rejects corrupted backups, rotates `instance_id`, and triggers connected client rescans.
  - Startup DB migration automatically creates a pre-migration backup.

## 4. API, MCP & Security Tests
- **OpenAPI conformance**: Validate every HTTP handler request/response against `openapi.yaml` in CI.
- **API & Web Editor concurrency**: Stale `expected_revision` from HTTP API, Web Editor, or MCP always returns `409 Conflict` immediately with diff summary (`<= 64 KiB`), never silently auto-merging. Trash restore into an occupied path returns `409` unless `target_path` is provided.
- **MCP tests (Streamable HTTP & stdio)**:
  - All 11 tools pass happy-path and permission-denial tests.
  - `write_file` creates missing parent folders; enforces `4 MiB` inline cap; fails on `create_only` collision; returns `409` + diff on stale `expected_revision` (or conflict copy with `force_conflict_copy=true`).
  - `patch_file` fails when search text matches 0 times or `> 1` times.
  - `read_file` enforces `256 KiB` default cap and binary guard (`<= 1 MiB` explicit base64 only).
  - `restore_version` restores both historical revisions and trashed files (rejects occupied path unless `target_path` set).
  - `list_dir` and `search_files` paginate (default `50`, max `100`) and enforce `256 KiB` response cap.
  - `resolve_conflict` clears the unresolved conflict flag.
  - Every tool description contains the untrusted-data prompt-injection warning.
- **Plug-and-play onboarding, sharing & security tests**:
  - `onno setup` creates owner automatically, stores credential in keychain (`0600` fallback), and `onno open` mints a single-use short-lived login link; second redemption or expired link fails (`401`/`403`).
  - `Host` and `Origin` header checks reject DNS-rebinding hosts and cross-origin browser requests (`403`).
  - Sharing defaults to loopback-only (`off`); turning sharing on/off updates listener state cleanly.
  - 24h join invite flow: `info` -> `claim` -> `pending_approval` (zero access before approval) -> host `approve` -> device receives scoped token once -> two-way sync succeeds; reused, expired, and rejected codes all fail; read-only and folder limits enforced; revoking cuts access at once.
  - MCP `get_skill` tool returns search/read/write/revision/untrusted-data guidance over both HTTP and stdio; agents can never delete permanently.
  - Cloud-synced folder backup: `onno backup <cloud-folder>/onno-backup` and `onno restore` verified end-to-end.
  - Fresh agent adversarial pass attacks invite, login-link, and local-hub `Host`/`Origin` paths, and follows `prompt.md` without builder notes.
  - Setup endpoint rejects missing/wrong one-time setup code.
  - Invite link works once and expires after 7 days; `onno admin reset-password` recovers admin account.
  - Repeated failed logins trigger progressive slowdown (`1s -> 30s` after 5 failures) without locking out the valid user; Argon2id hashing concurrency semaphore prevents memory spikes under parallel login bursts.
  - Password change invalidates all other sessions immediately.
  - Disabling a user, revoking a token, or letting a bearer token TTL expire (e.g., 1h sandbox token) immediately rejects requests and closes live SSE/MCP streams.
  - Connect code expires after 10 minutes and fails on second use.
  - Rate limiting: agent/API tokens enforce `600 reads/min` and `120 writes/min` (`429`); device sync/mount tokens allow unlimited req/min while enforcing max `8` concurrent transfers.
  - CSRF header required on state-changing cookie-authenticated endpoints; `Secure` cookie flag aligned with HTTPS / trusted proxy `X-Forwarded-Proto: https`.
  - TLS modes: non-loopback HTTP refused unless `--allow-insecure-http`; `X-Forwarded-*` ignored from untrusted CIDRs; self-signed cert renewal preserves private key; client rejects mismatched key pin.
  - Dedup oracle test: user B cannot skip uploading a chunk owned only by user A; no chunk-by-hash read endpoint exists.
  - Web preview headers: `X-Content-Type-Options: nosniff`; HTML and SVG previewed as source text only (never rendered) and downloaded as `Content-Disposition: attachment`; Markdown XSS payloads stripped; PDF.js scripts disabled.
  - Client token security: `0600` permissions on headless Linux token file; `ONNO_TOKEN` env var supported; log scan asserts zero passwords, tokens, or connect codes in hub/client logs.
  - Audit log records all required security/admin events with zero secret leakage.
  - CI dependency licence check passes (Apache-2.0 compatible; WinFsp FLOSS exception only).

## 5. Performance, Scale & Platform Tests
- **Scale envelope**: Hub running on **2 vCPU / 2 GB RAM** with **100,000 files** and **50 concurrent devices/agents** at **20 ops/s total** mixed workload achieves **p95 API/search latency `< 500 ms`** (excluding file transfer time), `0` `SQLITE_BUSY` errors, and `0` OOM.
- **Large file streaming**: Upload and download a **10 GiB** file end-to-end while asserting hub and client RSS stays **`<= 256 MiB`** per process.
- **LAN propagation SLA**: Small file edit (`<= 100 KiB`) propagates from Device A to Device B over LAN in `<= 5 seconds` (p95).
- **Platforms & installers**:
  - CI/test matrix across Windows 10/11 (`amd64`, `arm64`), macOS 13+ (`arm64`, `amd64`), Linux (`amd64`, `arm64`), and multi-arch Docker image. Any target unavailable in CI is marked **`UNVERIFIED`** and reported to the user.
  - Verify install script SHA-256 checksum validation, dependency bundling/auto-install, service auto-start across reboot (hub, sync, mount), `onno upgrade`, and `onno uninstall`.
- **Web UI E2E (Playwright)**:
  - Desktop + phone-width viewports (iOS Safari / Android Chrome simulation).
  - First-run setup, chunked web upload, 409 diff editor, history & trash restore, conflict resolution, selective sync folder management, ignored files view, HTML/SVG source-only preview, keyboard navigation, WCAG 2.1 AA automated `axe` contrast check, light/dark themes, and all 7 UI states (`synced`, `syncing`, `offline`, `conflict`, `empty`, `loading`, `error`).

## 6. Open Questions
- Confirm CI runner availability for Windows `arm64` and macOS/Windows reboot & mount tests (any unavailable target will be explicitly reported as `UNVERIFIED`).
