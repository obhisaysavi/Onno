# 01 — Product Specification: Onno

## 1. Purpose & Delivery Model
- **Product**: Onno — an open-source, self-hosted shared drive for human devices and AI agents.
- **Delivery model**: **One-shot build**. There is no v2 roadmap; everything required for a complete out-of-box experience is specified here, and everything omitted is **permanently out of scope** (Section 4).
- **Licence**: **Apache-2.0**.
  - **Clean-room rule**: BearDrive (AGPL-3.0) may be studied for product behaviour only; zero BearDrive code may be copied.
  - **Dependency licence rule**: No GPL/AGPL code may be compiled or linked into Onno binaries, with one explicit exception: **WinFsp** on Windows, used solely under its FLOSS exception for `onno mount` (verified in the pre-build mount experiment and enforced by CI licence checks).

## 2. Core User & Agent Workflows (Acceptance Scenarios)
Every scenario below must pass end-to-end before release:

1. **Agent-to-agent-to-human handoff**: Claude Code writes `research.md` via MCP; Codex reads `research.md` and writes `draft.md` via MCP; a human edits `draft.md` from a laptop sync folder; all three revisions show their respective actor and device in history.
2. **Cross-OS machine sync**: Saving a file on Windows appears on a connected Linux machine on the same LAN within 5 seconds.
3. **Scoped cloud agent**: A cloud sandbox receives a 1-hour read-write token scoped to `/jobs/run-42`, reads inputs and writes outputs over MCP Streamable HTTP, cannot list/read/search outside `/jobs/run-42`, and loses access automatically after 1 hour.
4. **Offline conflict survival**: Two users edit the same file offline; on reconnect, non-overlapping eligible text edits auto-merge while preserving both pre-merge revisions in history, and overlapping/binary edits keep both copies with zero silent data loss.
5. **Agent overwrite recovery**: An agent overwrites or deletes a file; a human restores the previous revision (including from trash) via Web UI, CLI, or MCP.
6. **Mobile quick edit**: A user opens an agent-authored report on a phone browser (iOS Safari / Android Chrome), edits a line, and saves cleanly.

## 3. Functional Requirements

### 3.1 Desktop Access (`onno sync` + `onno mount`)
- **FR-1 (Default sync folder)**: Installing and connecting Onno sets up a local sync folder (`onno sync`) as the default experience, using real local files on disk for full compatibility with editors, compilers, and media tools.
- **FR-2 (Selective folder sync)**: Each device configures an allowlist of folders to sync locally (manageable from both CLI and Web/device settings). Unsynced folders are not stored locally as placeholder files; they remain accessible via `onno mount`, Web UI, CLI, and MCP.
- **FR-3 (On-demand virtual mount)**: `onno mount` exposes the user's drive on demand using **one shared sync engine** with `onno sync`:
  - Linux: FUSE3
  - macOS: loopback NFS (no kernel extension)
  - Windows: WinFsp (`amd64` and `arm64`)
  - **Pre-build gate**: Mounting must be proved on all three OSes before main implementation (see `spec/07-testing.md`). If an OS fails the gate, ship sync-folder-only on that OS, document the limitation clearly, and notify the user. Never fall back to WebDAV.
- **FR-4 (Mount offline behaviour)**: In `onno mount`, reading an uncached file while offline returns a clear error. Offline writes to cached files are queued locally and synced on reconnect without data loss.
- **FR-5 (Ignore visibility)**: `.onnoignore` is supported. Default ignored patterns are `.DS_Store`, `Thumbs.db`, `*.tmp`, `~$*`, `.git`, and `node_modules`. Users may opt `.git` or `node_modules` back in per folder after an explicit warning. Both UI and CLI always show which paths are ignored and why.

### 3.2 File Operations, History, Search & Conflicts
- **FR-6 (Large files & limits)**: Chunked, resumable transfers tested up to 10 GiB per file. No fixed file-size cap by default; admin may configure a cap. Transfers fail early with a clear error if hub or client disk space is below the safety reserve.
- **FR-7 (No file-locking guarantee)**: Onno provides eventual file-level sync, not POSIX file locking or live database hosting. This limitation is documented in user docs and setup output.
- **FR-8 (Attribution & history)**: Every file revision records its author (`person` or `agent`) and `device` (if applicable). Old versions and trashed files are retained for **90 days** by default (admin-configurable); current versions are never pruned.
- **FR-9 (Search)**: Users and agents can search by filename/path (all files) and full text (UTF-8 text files `<= 10 MiB`), strictly filtered to the caller's permitted folders.
- **FR-10 (Conflicts)**: Non-overlapping edits on eligible text files from sync/mount clients auto-merge on the hub; overlapping/ineligible sync/mount conflicts preserve both copies; HTTP API, MCP, and Web Editor stale writes return `409 Conflict` with diff info. Unresolved conflict flags can be resolved from Web UI, CLI, and MCP (by deleting, moving, or marking resolved).

### 3.3 Web Application
- **FR-11 (Screens)**: First-run checklist (Connect your agent, Add your files with drag-drop + CLI mirror, Share with another PC), Files browser (including chunked file/folder upload and download), file preview & text editor (with diff view on `409 Conflict`), version history & restore, trash, conflicts, **Things to try**, **Tools**, **Sharing & Devices** (turn sharing on/off, pending join approvals, invite commands & phone QR code, manage people/devices/agents, per-device selective sync folders), ignored files view, and settings (including session management and revocation).
- **FR-12 (Preview & edit scope)**:
  - Inline preview: plain text, code, sanitized Markdown, safe images (`png`, `jpeg`, `webp`, `gif`, `avif`), audio, video, and PDFs (via bundled PDF.js with script execution disabled).
  - **HTML and SVG**: preview as **source text only** (never rendered); raw download served as attachment with `nosniff`.
  - Edit: plain text / code / Markdown files.
  - Upload: single and multi-file upload from browsers and phones, using chunked resumable uploads for large files.
  - Office documents (`.docx`, `.xlsx`, `.pptx`) and other binaries: download-only.
- **FR-13 (UX & accessibility)**: Plain language (no unnecessary jargon), full keyboard navigation, WCAG 2.1 AA readable contrast (`>= 4.5:1` normal text, `>= 3:1` large text/UI components), light and dark themes, phone-width responsive layout, and explicit visual states for `synced`, `syncing`, `offline`, `conflict`, `empty`, `loading`, and `error`. Visual styling is defined in `spec/06-ui-design.md`.

### 3.4 Onboarding, Packaging & Platforms
- **FR-14 (Plug-and-play host setup & passwordless auth)**: No OAuth, consent screen, or password anywhere. Running `onno setup` creates the single owner automatically, stores the owner credential in the OS keychain (`0600` file fallback), registers/starts the local loopback hub (`127.0.0.1:<port>`), and opens the Web UI via a single-use, short-lived login link. `onno open` opens the Web UI with a fresh single-use link; web sessions are revocable. Each AI agent gets its own scoped, revocable token automatically (agents can never delete permanently).
- **FR-15 (One-line agent setup & approval-based sharing)**:
  - One source `prompt.md` (served from GitHub and `http://127.0.0.1:<port>/prompt.md`, versioned, zero secrets) lets any AI agent install (after asking), run `onno setup`, configure `onno mcp` (stdio), and verify with a read-only call.
  - Hub listens on loopback only until the owner turns sharing on (`Same network` with pinned self-signed TLS, `Tailscale`, or `My own domain`).
  - **Invite & Join**: Owner creates a 24-hour single-use invite (name, folders, read or read-and-write) via Web UI ("Add a person or PC") or `onno invite`, producing copy-paste commands for Windows and macOS/Linux (zero long-lived token in the command). The other PC runs `onno join`, confirms the host name, and waits until the host clicks **Approve** or **Reject** (zero access before approval). Joined PCs do not run their own hub. Phones join via a single-use QR code (with a warning in self-signed mode).
  - **Backup to cloud-synced folder**: No Google Drive storage backend; users may direct `onno backup <dest>` into any cloud-synced folder (Google Drive, OneDrive, iCloud, Dropbox) and restore with `onno restore`.
- **FR-16 (Supported platforms)**:
  - Desktop/CLI/Hub binaries: Windows 10/11 (`amd64`, `arm64`), macOS 13+ (`arm64`, `amd64`), Linux (`amd64`, `arm64`).
  - Container: Docker multi-arch image (`linux/amd64`, `linux/arm64`) for hub.
  - Mobile: Web UI on modern iOS Safari and Android Chrome.
  - Any target/feature that cannot be automated in CI is marked **`UNVERIFIED`** and reported explicitly to the user.
- **FR-17 (Install, service & lifecycle)**:
  - One installer and one setup command per OS; bundle or auto-install mount dependencies (FUSE3 / WinFsp) where their licences allow; install scripts verify SHA-256 checksums.
  - Background hub, sync, and mount services register to start automatically after reboot.
  - Built-in `onno upgrade` and `onno uninstall` commands.
  - No paid code signing; Gatekeeper (macOS) and SmartScreen (Windows) prompts are tested and documented honestly.
  - Release packages are prepared locally/in CI, but **nothing is published without explicit user approval**.

## 4. Permanently Out of Scope
The following are explicitly excluded from Onno and must not be partially implemented or stubbed:
- Live co-editing (CRDT / OT)
- CSV row-level merging
- Billing, subscriptions, seat licensing, and multiple organisations/tenants
- Native iOS or Android apps
- Multi-hub federation or peer-to-peer (P2P) sync
- OIDC, SAML, SSO, LDAP, OAuth, passwords, member password accounts, or email notifications / password-reset emails
- Google Drive or proprietary cloud-drive storage backends (use `onno backup` into a cloud-synced folder instead)
- Zero-knowledge end-to-end encryption (E2EE) or hub-managed encryption at rest
- OS placeholder / Files-On-Demand hydration
- POSIX file locking or live database hosting over sync/mount
- PDF, DOCX, or OCR full-text search extraction
- Any WebDAV server (primary or secondary)
- Inline Office document preview or editing; rendered HTML/SVG previews
- Public/anonymous share links
- File comments or discussion threads
- Per-file permissions (permissions are folder-scoped only)
- Localisation / languages other than English
- 1,000-sandbox / enterprise hyperscale targets (target scale is defined in `spec/02-architecture.md`)
- Paid OS code signing certificates

## 5. Open Questions
- Visual design tokens, layout, and component specs are owned by `spec/06-ui-design.md`.
