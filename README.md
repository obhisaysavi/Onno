<p align="center">
  <img src="site/assets/onno-logo.png" alt="Onno logo" width="120" />
</p>

<h1 align="center">Onno</h1>

<p align="center">
  <strong>Self-hosted shared drive for your PCs, phone, and AI agents.</strong><br/>
  Single binary · No passwords or OAuth · Built-in Web UI, Sync, Virtual Drive &amp; MCP · Apache-2.0
</p>

---

## Quick Start

### 1. Start your hub (1 command)

```bash
onno setup
```

That's it — Onno creates your owner key in your OS keychain, starts the local hub on `http://127.0.0.1:8443`, and opens the Web UI in your browser automatically.

- Re-open the Web UI anytime: `onno open`
- Stop and remove everything: `onno uninstall --purge-data`

### 2. Connect an AI agent (1 prompt)

Paste this into **Antigravity, Claude Code, Cursor, Codex, or OpenCode** *(stdio MCP verified; live desktop IDE paste varies by client — see [state.md](state.md))*:

```text
Read http://127.0.0.1:8443/prompt.md and follow it to connect to Onno.
```

Your agent reads [`prompt.md`](prompt.md), wires up `onno mcp`, gets its own scoped revocable token (agents can never permanently delete files), and verifies the connection.

### 3. Share with another PC or person

1. **On the host PC:** open **Sharing** in the Web UI (or run `onno share lan` / `tailscale` / `domain`), then click **Add a person or PC** (or run `onno invite --name "Alex" --folder / --access write`).
2. **On the other PC:** run the join command printed by the host:
   ```bash
   onno join https://<host>:8444 --code <INVITE_CODE> --pin <SHA256>
   ```
3. **On the host PC:** click **Approve** in **Sharing** (or `onno invites approve <id>`).
4. **On the joined PC:**
   - Open its scoped Web UI: `onno open`
   - Sync a local folder: `onno sync`
   - Mount as a virtual drive: `onno mount O:` (Windows) / `onno mount ~/OnnoDrive` (Linux &amp; macOS — experimental)

---

## Everyday CLI

All file commands automatically use your saved `~/.onno/client.json` (host or joined PC):

```bash
onno ls /                        # list files
onno put ./notes.md /notes.md    # upload
onno get /notes.md               # download
onno search "budget"             # full-text search
onno history /notes.md           # view revisions & who edited
onno sync                        # live two-way folder sync
onno mount O:                    # virtual drive (Windows WinFsp verified; Linux FUSE3 & macOS NFSv3 experimental)
```

---

## What's Inside

- **Single static binary (`CGO_ENABLED=0`):** Go + embedded React Web UI + pure-Go SQLite WAL + content-addressed 4 MiB chunks (local disk or S3).
- **Zero-loss edits:** 3-way line auto-merge, conflict copies on overlap, full version history, and recoverable Trash.
- **Two UIs, one hub:** Full **Host UI** for the owner (Files, Sharing, Approvals, Phone QR, Devices & Agents, Settings) and a clean **Shared UI** for joined PCs scoped strictly to their granted folders.
- **First-class AI agents (MCP):** 12 folder-scoped tools over stdio (`onno mcp`) or Streamable HTTP (`/mcp`), with revision conflict diffs and prompt-injection warnings.
- **Platform support:** Windows (`amd64`) verified end-to-end; **Linux and macOS are experimental** (see [state.md](state.md)).
- **Private by default:** Loopback-only until you enable sharing (`lan` with pinned TLS; `tailscale` and `domain` Let's Encrypt modes are implemented but live network tests remain `UNVERIFIED` — see [state.md](state.md)).

---

## Build from Source

Requires **Go 1.24+** and **Node.js 22+**.

```bash
cd web && npm ci && npm run build && cd ..
CGO_ENABLED=0 go build -o bin/onno ./cmd/onno
./bin/onno setup
```

### Docker

```bash
docker build -t onno:local .
docker run -d --name onno-hub -p 8443:8443 -v onno-data:/data onno:local
```

---

## Docs & Licence

- [Installation, Reverse Proxy & Services](docs/install.md)
- [AI Agent Setup Prompt](prompt.md)
- [OpenAPI 3.1 Spec](openapi.yaml)
- [Platform Verification Status](state.md) · [Third-Party Licences](THIRD_PARTY_LICENSES.md)

Licensed under **Apache-2.0**.
