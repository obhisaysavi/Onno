# 03 — Sync Engine & Conflict Resolution Specification

## 1. Sync Model & Change Ordering
- **Authoritative Hub**: The hub assigns a monotonic global `change_id` (64-bit integer) to every committed mutation and a monotonic per-file `revision` integer (`1, 2, 3...`). Every file/folder also has a stable immutable `entry_id` (UUID) so the hub can distinguish edits/renames/deletes of the same logical file across offline periods.
- **Change log retention**: Hub retains `changes` rows for **90 days** (matching version retention).
- **Cursor & `instance_id` validation**:
  - Every sync client stores `(hub_instance_id, last_change_id)` locally.
  - On every SSE connect or delta poll (`GET /api/v1/changes`), client sends `instance_id` and `since=last_change_id`.
  - If `instance_id` mismatches (e.g. hub restored from backup) OR `since` is older than the hub's retained `changes` log, the hub forces a **full rescan/resync** (never trusting old cursors).

## 2. Change Detection, Local Watching & Propagation
- **Remote -> Local**:
  - Primary: persistent SSE stream (`GET /api/v1/events?since=<change_id>&instance_id=<id>`).
  - Fallback: 60-second delta reconcile poll (`GET /api/v1/changes?since=<change_id>&instance_id=<id>`) whenever SSE is disconnected or idle.
  - LAN SLA: a small file edit (`<= 100 KiB`) on one online device propagates to another online device on the same LAN within **5 seconds** (p95).
- **Local -> Remote (`onno sync`)**:
  - Real-time watcher (`fsnotify`) with **500 ms stability debounce** (waits until size and mtime stop changing).
  - **Full local rescan** at daemon startup and every **10 minutes** to catch any missed OS watcher events.
  - **Locked/open files**: If a local file cannot be read or replaced because another process holds a lock, retry with exponential backoff (`2s`, `4s`, `8s`, ..., capped at `60s`), surface a warning in UI/CLI after `5 minutes`, and **never discard** the pending change.
  - **Atomic local writes**: Downloads write to a temporary file in the sync metadata staging directory and atomically rename into place once SHA-256 is verified.
  - **Concurrency limit**: Each sync/mount device limits concurrent chunk/file transfers to **8** (configurable).

## 3. Selective Sync & Mount Offline Rules
- **Selective sync**: Each device maintains a per-device folder allowlist (`device_sync_folders`), configurable from CLI (`onno sync folders ...`) and Web UI. Only allowlisted folders are materialized in the local sync folder. No placeholder files are created for unselected folders.
- **`onno mount` offline rules**:
  - Reading an uncached file while offline returns a clear filesystem error (`EIO`/`ENETDOWN`) and surfaces an offline state in UI/CLI.
  - Modifying a cached file while offline writes to the local persistent writeback queue (bounded by local disk safety reserve: 5% of disk, min `1 GiB`, max `10 GiB`; returns `ENOSPC` / clear error before breaching reserve). Queued writes upload and reconcile on reconnect with zero silent loss.
  - Mount writes follow the same conflict-copy and hub-side 3-way merge rules as `onno sync` (never discarding local edits).

## 4. Path Normalization, Invalid Names & Ignore Rules
- **Unicode normalization**: All paths are normalized to **Unicode NFC** before comparison, storage, or upload.
- **Case handling**: Hub enforces **case-preserving, case-insensitive uniqueness** per directory (`Readme.md` and `readme.md` cannot coexist as two canonical live entries in the same folder).
  - If a Linux client creates a case-only duplicate locally, the sync client uploads the second file as a **conflict copy** rather than failing silently or breaking Windows/macOS peers.
- **Cross-OS invalid names**:
  - Forbidden: Windows reserved device names (`CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, with or without extension), trailing dot (`.`) or trailing space, characters `: * ? " < > | \`, and ASCII control characters `0x00`–`0x1F`.
  - **HTTP API / MCP**: Reject immediately with `400 Bad Request` and an explicit reason.
  - **Local sync client**: Leave the local file untouched, do **not** upload it, and display the path and reason clearly in UI and `onno status` / `onno ignored`.
- **`.onnoignore` & defaults**:
  - Default ignored patterns: `.DS_Store`, `Thumbs.db`, `*.tmp`, `~$*`, `.git`, `node_modules`.
  - Users can opt `.git` or `node_modules` back in per folder via explicit override after acknowledging a warning.
  - Ignored files and the rule ignoring them are always visible in UI and CLI (`onno ignored`).
- **Filesystem metadata**:
  - **Symlinks**: Ignored with a visible warning; never followed outside the sync root.
  - **Executable bit (`+x`)**: Synced on Linux and macOS; preserved as metadata on Windows.
  - **Empty directories**: Synced as first-class directory entries.
  - **No file locking**: Documented as eventual file-level sync; no POSIX lock or live-DB guarantees.

## 5. Hub-Side 3-Way Text Auto-Merge
- **Single implementation & scope**: All 3-way merges execute exclusively on the **hub** and are triggered **only for `onno sync` and `onno mount` client commits**. HTTP API, MCP, and Web Editor stale writes do **not** auto-merge; they return `409 Conflict` immediately (Section 6).
- **Eligibility criteria (ALL must hold)**:
  1. Valid UTF-8 with no NUL (`0x00`) bytes.
  2. File size `<= 5 MiB` (base, hub head, and incoming version).
  3. Common ancestor revision still exists in hub history and blob store.
  4. File extension is **not** in the structured/fragile exclusion list: `.json`, `.yaml`, `.yml`, `.toml`, `.xml`, `.csv`, `.lock`, `.ipynb`, `.svg`.
- **Format preservation**: Merge preserves the file's original line endings (`LF` vs `CRLF`) and UTF-8 BOM (if present).
- **Clean merge outcome**:
  - If hunks do not overlap, hub commits a new revision with `author` = merging client, `parent_rev_id` = hub head, and `merge_parent_rev_id` = incoming pre-merge revision.
  - Both pre-merge versions remain stored and restorable in version history.
- **Fallback to conflict**: If eligibility fails (binary, `> 5 MiB`, excluded extension, missing common ancestor) OR hunks overlap, do **not** auto-merge; create a conflict copy (Section 6).

## 6. Conflict Resolution Matrix
Every conflict scenario has one deterministic, testable outcome:

| Scenario | Client / Surface | Deterministic Outcome |
|---|---|---|
| Overlapping edit / ineligible auto-merge | `onno sync` or `onno mount` | Hub head stays at canonical path; conflicting local version is uploaded as `<stem>.conflict-<actor>-<YYYYMMDD-HHMMSS><ext>` and flagged unresolved (`entries.is_conflict = true`). |
| Stale `expected_revision` on write | HTTP API & MCP | Always return `409 Conflict` immediately with current revision metadata + diff summary (capped at `64 KiB`), unless caller explicitly sets `force_conflict_copy=true` (writes only). |
| Stale `expected_revision` on move or delete | HTTP API & MCP | Always return `409 Conflict` immediately (`force_conflict_copy` is rejected on move/delete). |
| Stale `expected_revision` on save | Web Editor | Counts as an API caller: always returns `409 Conflict` immediately; Web Editor displays side-by-side/inline diff so user can merge or save as copy. |
| Create at existing path | HTTP API / MCP (`create_only`) | Fail with `409 Conflict`; never overwrite. |
| Trash restore when live file occupies original path | HTTP API / MCP / Web | Return `409 Conflict` unless caller supplies an explicit `target_path` (no `force_conflict_copy` on restore). |
| Delete vs. Edit (matched by `entry_id`) | Any offline/concurrent pair | **Edit wins**: file stays/resurrects at the edited content; deletion event is recorded in history. |
| Rename vs. Edit (matched by `entry_id`) | Any offline/concurrent pair | **Apply edit at new path**: file ends at the renamed path with the edited content. |
| Rename vs. Rename (same `entry_id` moved to two paths) | Any offline/concurrent pair | **Keep both**: earlier commit keeps its target path; second commit stays at its requested target path as-is (adding `.conflict-...` only if that target path already exists) and is flagged `is_conflict = true` in `list_conflicts`. |
| Folder deleted vs. child added/edited | Any offline/concurrent pair | **Keep folder and added/edited children**: folder survives containing the added/edited files; unaffected siblings stay deleted in trash. |
| Case collision from Linux client | `onno sync` | Upload second file as a conflict copy so case-insensitive OSes never break. |

### Conflict Filename & Resolution Rules
- **Conflict copy format**: `<stem>.conflict-<actor>-<YYYYMMDD-HHMMSS><ext>` (UTC timestamp).
- `<actor>` is sanitized to `[a-zA-Z0-9_-]` so the filename is valid on Windows, macOS, and Linux.
- **Collision avoidance**: If the generated conflict filename already exists, append `-2`, `-3`, etc. before `<ext>`. Conflict copies **never** overwrite each other.
- **Resolving conflicts**: A flagged conflict entry (`is_conflict = true`) can be resolved from **Web UI, CLI (`onno resolve`), and MCP (`resolve_conflict`)** by deleting the entry, moving/renaming it, or explicitly marking it resolved (`conflict_resolved_at` set, `is_conflict = false`).

## 7. Safety Guards & Retention
- **Mass-delete guard**: A sync device pauses deletion propagation, surfaces an alert in UI/CLI, and waits for explicit user confirmation before sending deletes to the hub whenever **any** of the following occur in a single sync cycle:
  1. Pending local deletions exceed **50 files**, OR
  2. Pending local deletions are **>= 10 files AND > 25%** of the synced folder's file count, OR
  3. The local **sync root is missing or unreadable** (whatever the file count), OR
  4. **Every file** in a synced folder containing **>= 2 files** would be deleted at once (whatever the count).
- **Retention**: Superseded revisions, trashed files, and `changes` rows are retained for **90 days** by default (admin-configurable). Current live revisions are never pruned.

## 8. Open Questions
- Exact UX copy for mass-delete prompts and conflict resolution dialogs is governed by `spec/06-ui-design.md`.
