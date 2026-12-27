# 02 — System Architecture: Onno

## 1. High-Level Topology
- **Hub-and-spoke**: A single self-hosted **Hub** is the sole authoritative source of truth for metadata, revisions, change ordering, permissions, and blobs.
- **Single binary (`onno`)**: Written in Go, compiled per OS/arch, bundling:
  - Hub server (HTTP API, MCP Streamable HTTP, SSE event stream, embedded React/TypeScript/Vite Web UI via `embed.FS`).
  - Client daemon (`onno sync` local folder watcher/syncer + `onno mount` virtual FS backed by the **same shared sync engine**).
  - CLI (`onno ls/get/put/...`, `onno connect`, `onno backup`, `onno restore`, `onno admin`, `onno upgrade`, `onno uninstall`).
  - Local MCP stdio bridge (`onno mcp`).
- **Build target**: Aim for `CGO_ENABLED=0` in every binary, including `onno mount`. The pre-build mount experiment must prove whether any OS requires CGO and report findings before main implementation.

## 2. Pre-Build Mount Experiment Gate
Before implementing the main application, run a standalone proof-of-concept across Linux (FUSE3), macOS (loopback NFS, no kext), and Windows (WinFsp on `amd64` and `arm64`):
- Verify one-command install steps (including bundling or auto-installing dependencies where licences allow), admin/elevation requirements, dependency licences (confirming WinFsp FLOSS exception compatibility with Apache-2.0), and `CGO_ENABLED=0` feasibility.
- Verify offline behaviour: reading uncached files returns a clear error; writing cached files queues changes safely without loss.
- **Decision rule**: If an OS fails the experiment, ship `onno sync` (sync-folder-only) on that OS, document clearly, and notify the user. Do not introduce WebDAV. Any platform/architecture that cannot be verified in available runners is marked `UNVERIFIED` and reported to the user.

## 3. Metadata Store (SQLite)
- **Driver**: Pure-Go SQLite (`modernc.org/sqlite`), WAL mode enabled.
- **Concurrency**: Dedicated single-writer connection pool (`MaxOpenConns(1)`) + separate concurrent reader pool to prevent `SQLITE_BUSY` write races.
- **Hub `instance_id`**: Random UUID generated on initial hub setup and stored in DB metadata. `onno restore` **must rotate `instance_id`** so all clients detect backup restoration and perform a full rescan rather than trusting stale cursors.
- **Schema migrations**: Before applying any database migration on startup, the hub automatically creates a timestamped backup of the SQLite database.
- **Core tables (logical model)**:
  - `hub_meta` (`instance_id`, `schema_version`, configurable admin settings: retention days, max file size, disk reserve, rate limits, S3 LRU cap, plus `host_name` and `sharing` config: `mode` [`off`|`lan`|`tailscale`|`domain`], `listen_addr`, `domain`, `public_url`)
  - `users` (`id`, `username`, `password_hash` [empty for passwordless owner], `role` [`admin`|`member`], `disabled_at`, `password_changed_at`)
  - `login_links` (`id`, `code_hash`, `user_id`, `purpose` [`open`|`phone`], `expires_at` [5 min], `used_at`, `created_at`) — single-use short-lived links for `onno open` and phone QR codes
  - `join_invites` (`id`, `code_hash`, `name`, `grants_json`, `status` [`pending_claim`|`pending_approval`|`approved`|`rejected`], `device_name`, `device_os`, `claim_secret_hash`, `issued_token_id`, `issued_token_enc` [ephemeral in-memory/one-time delivery cleared on pickup], `expires_at` [24 hours], `claimed_at`, `decided_at`, `created_at`)
  - `sessions` (`id`, `user_id`, `token_hash`, `csrf_token`, `label`, `last_seen_at`, `expires_at`, `revoked_at`)
  - `user_folder_grants` (`user_id`, `path_prefix`, `mode` [`read`|`write`])
  - `tokens` (`id`, `user_id`, `token_type` [`device`|`agent`|`api`], `actor_type` [`person`|`agent`], `actor_name`, `device_name`, `token_hash`, `expires_at`, `revoked_at`)
  - `token_folder_grants` (`token_id`, `path_prefix`, `mode` [`read`|`write`])
  - `device_sync_folders` (`token_id`, `path_prefix`) — per-device selective sync allowlist
  - `connect_codes` (`code_hash`, `user_id`, `device_name`, `grants_json`, `expires_at` [10 min], `used_at`)
  - `entries` (`id`, `parent_id`, `path_nfc`, `path_ci`, `is_dir`, `current_revision_id`, `deleted_at`, `executable`, `is_conflict`, `conflict_resolved_at`)
    - Partial unique index: `UNIQUE(path_ci) WHERE deleted_at IS NULL` so trashed entries never block creating a new file at the same path.
    - Conflict flag lives on `entries` so subsequent edits to a conflict file preserve unresolved status until explicitly resolved, moved, or deleted.
  - `revisions` (`id`, `entry_id`, `rev_num`, `parent_rev_id`, `merge_parent_rev_id`, `size_bytes`, `sha256`, `mime_type`, `author_type`, `author_name`, `device_name`, `created_at`)
  - `revision_chunks` (`revision_id`, `chunk_index`, `chunk_hash`, `chunk_size`)
  - `chunks` (`chunk_hash`, `size_bytes`, `created_at`, `gc_marked_at`)
  - `upload_sessions` (`id`, `user_id`, `token_id`, `entry_id`, `target_path`, `total_size`, `client_mode` [`api`|`sync`|`mount`], `expected_revision`, `create_only`, `force_conflict_copy`, `executable`, `idempotency_key`, `expires_at` [24h], `committed_rev_id`) — hub restricts `sync`/`mount` `client_mode` to `device` tokens only.
  - `changes` (`change_id` monotonic PK, `entry_id`, `event_type`, `path_nfc`, `rev_num`, `created_at`) — retained for **90 days** (aligned with version retention).
  - `audit_log` (append-only security & admin events)

## 4. Content-Addressed Blob Storage
- **Chunk format**: Fixed **4 MiB** (`4,194,304` bytes) chunks addressed by `sha256(chunk)`. Files `<= 4 MiB` consist of a single chunk. Each revision records its ordered chunk list plus whole-file SHA-256.
- **Storage layout**: `blobs/<first-2-hex>/<sha256>` on local disk (default) or S3-compatible object storage (optional).
- **Streaming requirement**: Large files must always be streamed chunk-by-chunk across hub, client, CLI, and mount. Never buffer an entire file in memory; RSS must stay `<= 256 MiB` per process during 10 GiB transfers.
- **Disk space guard**: Before accepting uploads or writing blobs, hub and clients check available disk space against a safety reserve of **5% of disk capacity, clamped to at least 1 GiB and at most 10 GiB** (admin-configurable) and refuse writes early with an explicit error (`507 Insufficient Storage` on hub; `ENOSPC` / clear error on client/mount).
- **Access-controlled deduplication**:
  - A caller may skip uploading an existing chunk **only** if they already hold read permission on at least one non-deleted file revision containing that chunk. Otherwise they must transmit the chunk bytes.
  - No endpoint may read a chunk by hash alone; all reads go through `(file, revision)` with full permission enforcement.
- **S3-compatible backend**:
  - Hub proxies and streams all chunk reads/writes to S3 (supports path-style and virtual-host addressing), verifying SHA-256 on every chunk.
  - Optional configurable local LRU disk cache on hub for hot S3 chunks (default **2 GiB**).
  - No presigned direct-to-S3 client URLs.
  - S3 stores blobs only; SQLite metadata remains on hub disk and must be included in backups.
  - Tested against a maintained S3 server (**Garage** or **SeaweedFS**), not archived MinIO community edition.

## 5. Retention, Garbage Collection & Backup/Restore
- **Retention**: Configurable retention window, default **90 days**, for superseded revisions, trashed items, and `changes` log rows. A file's current live revision is never pruned.
- **Mark-and-sweep GC**:
  1. Daily retention job deletes expired non-current revisions, expired trash entries, and expired `changes` rows (`> 90 days`).
  2. GC marks chunks not referenced by any `revision_chunks` row or active `upload_sessions` row.
  3. After a **24-hour grace period**, GC rechecks **inside the SQLite write transaction** that no revision or upload session referenced the chunk since marking before deleting the metadata row and unlinking the blob.
- **Backup (`onno backup <dest>`)**:
  - Pauses GC for the duration of the backup.
  - Produces a consistent SQLite snapshot (`VACUUM INTO`) **and** copies all referenced blob bytes (both local-disk and S3-backed hubs) into the backup archive/directory.
- **Restore (`onno restore <src>`)**:
  - Restores SQLite DB and blobs, verifies every chunk and file SHA-256 hash, fails cleanly on corruption, and rotates hub `instance_id`.

## 6. Full-Text Search
- **Engine**: SQLite **FTS5** with the **`trigram`** tokenizer (supports substring/partial-word queries, source code identifiers, and non-English text).
  - Pre-build verification: confirm `modernc.org/sqlite` includes FTS5 trigram support and measure index size overhead; report to the user if index size exceeds **4x raw text size**.
- **Indexing scope**:
  - Filenames and paths indexed synchronously for **all** non-deleted entries.
  - File contents indexed asynchronously by a background worker for valid UTF-8, NUL-free text files `<= 10 MiB`.
- **Permission filtering**: Folder permission predicates are applied **before** SQL `LIMIT` / pagination so restricted files never leak via result counts or empty pages.

## 7. Shared Client Sync Engine & Services
- One internal Go engine handles remote delta polling/SSE, local state DB (SQLite), chunk transfer queue (capped at **8 concurrent transfers per device**), conflict handling, and `.onnoignore` evaluation.
- `onno sync` binds the engine to a local directory with `fsnotify` + periodic full rescans.
- `onno mount` binds the same engine to a virtual filesystem adapter (FUSE3 / loopback NFS / WinFsp) backed by a bounded local LRU read cache (default **2 GiB**, configurable) and persistent offline writeback queue (which refuses new offline writes cleanly with `ENOSPC` / clear error before breaching local disk reserve).
- **Loopback-only default & sharing listener**: By default, the hub binds strictly to loopback (`http://127.0.0.1:<port>`) and validates `Host` and `Origin` headers on every request so other websites cannot reach the local hub. When the owner turns sharing on (`lan`, `tailscale`, or `domain`), the hub activates its network listener with TLS (self-signed SPKI-pinned for LAN, Tailscale HTTPS/pinned TLS, or Let's Encrypt ACME for custom domain) and shuts it down cleanly if sharing is turned off.
- **OS services & lifecycle**:
  - One installer script for Windows (`scripts/install.ps1`) and one for macOS/Linux (`scripts/install.sh`) verifying SHA-256 checksums and registering an auto-start service surviving reboot.
  - `onno setup` initializes the owner account automatically, stores credentials in OS keychain (`0600` fallback), starts/connects the local hub, and opens the Web UI via `onno open`.
  - Joined PCs (`onno join`) never run their own hub; they talk solely to the host hub.
  - `onno upgrade` verifies SHA-256 checksums before replacing the binary and restarting services.
  - `onno uninstall` cleanly stops services, unmounts active drives, removes binaries/service definitions, and preserves user data unless `--purge-data` is passed.

## 8. Performance & Scale Envelope
All architecture decisions and load tests target:
- **100,000 files** in a single hub.
- **50 concurrent devices/agents** generating **20 ops/s total** mixed workload on a **2 vCPU / 2 GB RAM** hub host.
- **p95 API/search latency `< 500 ms`** (excluding file transfer time), `0` `SQLITE_BUSY` errors, `0` OOM.
- **10 GiB** single-file chunked upload/download with **`<= 256 MiB` RSS** per process.
- **<= 5 seconds** propagation of a small file change (`<= 100 KiB`) between two online devices on a LAN.

## 9. Open Questions
- Confirm during the pre-build experiment whether any OS mount adapter (Linux FUSE3, macOS loopback NFS, Windows WinFsp `amd64`/`arm64`) requires `CGO_ENABLED=1` or can stay `CGO_ENABLED=0`.
- Confirm FTS5 `trigram` tokenizer availability and whether index size stays `<= 4x` raw text size in `modernc.org/sqlite` during the pre-build experiment.
