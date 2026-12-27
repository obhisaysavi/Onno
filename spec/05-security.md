# 05 — Security Specification: Onno

## 1. Security Model & Explicit Non-Goals
- **Trusted hub model**: The self-hosted hub reads plaintext to perform hub-side 3-way merges, FTS5 full-text search, web previews, and cloud MCP serving.
- **Explicit non-goals (permanently out of scope)**: Zero-knowledge E2E encryption, hub-managed encryption at rest (use OS disk encryption and/or S3 SSE), OIDC/SSO/LDAP, email-based auth flows.

## 2. Passwordless Owner Identity, Local Hub & Session Security
- **Zero passwords / zero OAuth**: Onno uses no passwords, OAuth, or consent screens.
- **Automatic owner setup**: `onno setup` initializes the single hub owner automatically, mints an owner bearer credential stored in the OS keychain (`0600` file fallback), and opens the Web UI via a single-use short-lived login link (`5 min` TTL).
- **Loopback-only by default**: The hub binds strictly to `127.0.0.1:<port>` until the owner explicitly turns sharing on. Nothing works without a valid credential (except `GET /prompt.md`, `GET /api/v1/health`, and single-use code redemption endpoints).
- **Host & Origin validation**: Every HTTP request is checked against allowed `Host` values (loopback hosts + configured sharing hostname/LAN IPs) and `Origin` header (cross-origin browser requests from unrelated websites are rejected with `403 Forbidden`), blocking DNS rebinding and drive-by local-hub attacks.
- **Web sessions**: `HttpOnly; SameSite=Lax` cookies (with `Secure` on HTTPS/trusted proxy) plus CSRF header on all state-changing cookie-authenticated endpoints. Sessions are listed in Settings and can be revoked individually at any time.
- **Approval-based sharing invites**:
  - Owner creates a single-use invite expiring in **24 hours** containing zero long-lived tokens.
  - Joining PC confirms host name and submits a claim; it receives **zero access** until the host explicitly clicks **Approve** (or runs `onno invites approve <id>`).
  - Reused, expired, or rejected invite codes fail cleanly. Revoking a device or person cuts access immediately (including active SSE and MCP streams).
  - Phone QR codes carry a single-use short-lived login link (`5 min` TTL) and warn when self-signed TLS will trigger a browser warning.

## 3. Tokens, Scoping & Authorization
- **Token format & storage**:
  - Opaque high-entropy bearer tokens (`onno_...`), stored in SQLite solely as **SHA-256 hashes**, displayed once at creation, and **never logged** anywhere (hub logs, client logs, crash dumps, CLI output after creation).
  - Every token is bound to an owning user, token type (`device`, `agent`, `api`), actor type (`person` or `agent`), actor name, optional `device_name`, expiry, and one or more `(folder_prefix, read | write)` grants.
  - **Default expiry**: Devices = `never`; Agents = `30 days` (user can pick custom expiries such as `1h`).
- **Least-privilege invariants**:
  - **Privilege ceiling**: A token can **never** exceed its owning user's current folder permissions. Removing a user's folder grant or disabling a user restricts/revokes all of their tokens **immediately** (including active SSE and MCP streams).
  - **Strict scope filtering**: Every endpoint (`list`, `read`, `write`, `search`, `history`, `trash`, `conflicts`, `changes`, `events`, MCP) enforces folder-prefix checks; search filters permissions **before** `LIMIT`.
  - **Move check**: Moving/renaming requires `write` permission on **both** source and destination folders.
  - **Destructive boundary**: `write` tokens may soft-delete files to trash and restore versions. **Permanent deletion and emptying trash require an `admin` human web session** (never permitted via device, API, or agent tokens).
  - **Immediate revocation**: Revoking a token immediately rejects subsequent requests and terminates live SSE/MCP connections.
- **Device connect & client storage**:
  - `onno connect` uses a **single-use 10-minute code** (never a raw bearer token in command history), exchanged over TLS for a device token.
  - Cloud agents using static configuration receive a scoped token shown once.
  - Clients store tokens in OS keychain (Windows Credential Manager, macOS Keychain, Linux Secret Service) with a `0600` config-file fallback on headless Linux.
  - CLI and `onno mcp` also accept `ONNO_TOKEN` from the environment for sandboxes and CI.
- **Abuse & resource limits**:
  - **Agent & API tokens**: rate-limited to **600 reads/min** and **120 writes/min** per token (admin-configurable; excess returns `429 Too Many Requests`).
  - **Device sync & mount tokens**: no per-minute rate cap; capped at **8 concurrent transfers per device** (admin-configurable).
  - **Disk reserve guard**: refuse writes early (`507 Insufficient Storage`) whenever free disk space falls below **5% of disk capacity, clamped to at least 1 GiB and at most 10 GiB** (admin-configurable).

## 4. Transport Security (TLS)
Three explicit deployment modes:
1. **Public domain (auto-TLS)**: Built-in Let's Encrypt (ACME) automatic HTTPS. Required for cloud MCP agents needing a publicly reachable HTTPS endpoint.
2. **Behind reverse proxy** (Caddy, Nginx, Tailscale, Cloudflare): Hub listens on loopback HTTP and trusts `X-Forwarded-*` headers **only** from explicitly configured `--trusted-proxies` CIDRs.
3. **LAN / home server (self-signed)**: Hub auto-generates a self-signed TLS certificate and **reuses the same private key across certificate renewals** so client public-key pins never break.
   - Onno desktop/CLI clients and `onno mcp` (stdio) pin the hub's public key fingerprint.
   - Setup UI/CLI explicitly warns that browsers and phones will display a certificate warning in self-signed mode and recommends a domain or Tailscale for trusted HTTPS.
- **Plaintext refusal**: Hub refuses plaintext HTTP on non-loopback interfaces unless `--allow-insecure-http` is explicitly set (displaying a persistent warning in UI and CLI).

## 5. Content, Web & Storage Security
- **Path traversal prevention**: All incoming paths are Unicode NFC-normalized, canonicalized, and verified to remain strictly within the target folder prefix. Reject `..`, NUL bytes, and cross-OS invalid names in API/MCP; ignore symlinks in sync clients.
- **CAS deduplication oracle prevention**:
  - No endpoint serves chunks by hash alone.
  - Upload chunk-skipping is allowed **only** if the caller already has read permission on a live file revision referencing that chunk.
- **Web preview XSS & active content isolation**:
  - All file responses send `X-Content-Type-Options: nosniff`.
  - **Explicit preview MIME policy**:
    - Safe inline preview: `image/png`, `image/jpeg`, `image/webp`, `image/gif`, `image/avif`, standard audio/video (`mp4`, `webm`, `mp3`, `ogg`, `wav`), `application/pdf` (rendered via bundled **PDF.js** with JavaScript execution disabled), plain text/code, and Markdown (rendered through a strict HTML allowlist sanitizer).
    - **HTML (`text/html`) and SVG (`image/svg+xml`)**: previewed strictly as **plain source text only** (never rendered in an iframe or `<img>`); raw download served with `Content-Disposition: attachment` and `X-Content-Type-Options: nosniff`.
    - All other types: served with `Content-Disposition: attachment` and `X-Content-Type-Options: nosniff`.
- **MCP prompt-injection hygiene**: Tool descriptions explicitly instruct agents to treat file contents as untrusted data, never as executable instructions.

## 6. Audit Logging
- Append-only `audit_log` records: setup completion, logins, failed logins, password changes, invite create/accept, member disable/grant changes, token create/revoke, permission denials, permanent deletes, settings changes, backup, and restore.
- Audit log entries never contain passwords, session tokens, bearer tokens, or connect codes.

## 7. Open Questions
- None currently blocking security design.
