# Onno Agent Setup Prompt

> **Version:** `1.0.0`
> **Source:** `https://raw.githubusercontent.com/obhisaysavi/Onno/main/prompt.md` (also served at `http://127.0.0.1:<port>/prompt.md` by a running Onno hub)
> **Security:** This file contains zero secrets. Never paste tokens into chat logs or commit them to repositories.

Follow these steps in order to connect this AI client to Onno. **Re-running this guide is idempotent** — if Onno, the hub, and the MCP entry already work, change nothing.

---

## Step 1 — Detect OS, Architecture, and AI Client

1. Check the operating system and CPU architecture:
   - **Windows**: `amd64` or `arm64` (PowerShell: `$env:PROCESSOR_ARCHITECTURE`)
   - **macOS**: `arm64` (Apple Silicon) or `amd64` (Intel) (`uname -s && uname -m`)
   - **Linux**: `amd64` or `arm64` (`uname -s && uname -m`)
2. Identify which AI client you are running in (OpenCode, Claude Code, Codex, Cursor, Antigravity, or another MCP-capable client).

---

## Step 2 — Reuse Existing Install, Hub, and MCP Entry

Before installing or changing anything, check what is already working:

1. Check if `onno` is already installed (`onno --version`).
2. Check if this PC is already connected or running a hub (`onno status --json`):
   - **Joined PC** (connected to another host's hub): `onno status --json` reports a remote `hub_url` and `role: "joined"`. Do **not** run `onno setup` or start a local hub — reuse the existing joined connection and proceed to Step 5.
   - **Host PC** with a running hub: `onno status --json` reports `hub_running: true` and `local_url`. Reuse it and proceed to Step 5.
3. Check if an `onno` MCP server entry is already configured in this client AND works when you call a read-only tool (`get_skill` or `list_dir` with `path: "/"`).
   - If the binary, connection, and MCP server all work: **stop here** and report that Onno is already connected (make zero changes).

---

## Step 3 — Install Onno (Ask First)

If `onno` is **not** installed:

1. **Explain to the user what will be installed and ask for permission first**:
   - Single static `onno` binary (`CGO_ENABLED=0`) placed in `~/.local/bin/onno` (macOS/Linux) or `%LOCALAPPDATA%\Programs\onno\onno.exe` (Windows).
   - Background service registered to survive reboot.
   - Verified against `SHA256SUMS` from a tagged release before installation.
   - No admin rights are required unless the user later chooses to install WinFsp or adjust firewall rules.
2. **Wait for explicit user approval**, then run the installer for their OS with a pinned release tag (replace `<vX.Y.Z>` with the latest tagged release):
   - **Windows (PowerShell)**:
     ```powershell
     & ([scriptblock]::Create((irm https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.ps1))) -Version <vX.Y.Z>
     ```
   - **macOS & Linux (`sh`)**:
     ```sh
     curl -fsSL https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.sh | sh -s -- --version <vX.Y.Z>
     ```
   - *Note if no public tagged release is published yet*: tell the user honestly that the public release download is not live yet, and offer to build locally if the repository is checked out (`go build -o onno ./cmd/onno`).
3. Confirm `onno --version` succeeds after installation.

---

## Step 4 — Run `onno setup` (Host PC Only)

Skip this step if Step 2 detected a **joined PC**.

1. Run:
   ```sh
   onno setup
   ```
   - `onno setup` automatically creates the owner account (no passwords, no OAuth), stores the owner credential in the OS keychain (`0600` file fallback on headless Linux), starts the loopback-only hub (`127.0.0.1:<port>`), registers the background service, and opens the Web UI in the user's browser.
   - Use the exact local hub address that `onno setup` prints (for example `http://127.0.0.1:8443`).
   - Re-running `onno setup` is safe and reuses the existing owner and hub.

---

## Step 5 — Add `onno mcp` (Stdio) Without Removing Other MCP Servers

Configure `onno mcp` over **stdio**. Never delete or overwrite existing MCP servers in the user's config — merge the `onno` entry into the existing config object/table.

When `onno mcp` starts for the first time, it automatically provisions its own scoped, revocable agent token (agents can never permanently delete files). Pass `--agent "<Client Name>"` so revisions show the client name clearly.

### OpenCode
Edit `~/.config/opencode/opencode.json` (or project `opencode.json`) and add under `"mcp"` without removing existing entries:
```json
{
  "mcp": {
    "onno": {
      "type": "local",
      "command": ["onno", "mcp", "--agent", "OpenCode"],
      "enabled": true
    }
  }
}
```

### Claude Code
Run the built-in CLI command (preserves all other MCP servers):
```sh
claude mcp add onno -- onno mcp --agent "Claude Code"
```
Or merge into `~/.claude.json` under `"mcpServers"`:
```json
{
  "mcpServers": {
    "onno": {
      "command": "onno",
      "args": ["mcp", "--agent", "Claude Code"]
    }
  }
}
```

### Codex
Edit `~/.codex/config.toml` and append without removing other `[mcp_servers.*]` tables:
```toml
[mcp_servers.onno]
command = "onno"
args = ["mcp", "--agent", "Codex"]
```

### Cursor
Edit `~/.cursor/mcp.json` (or `.cursor/mcp.json`) and merge under `"mcpServers"`:
```json
{
  "mcpServers": {
    "onno": {
      "command": "onno",
      "args": ["mcp", "--agent", "Cursor"]
    }
  }
}
```

### Antigravity
Edit `~/.gemini/antigravity/mcp_config.json` and merge under `"mcpServers"` without removing existing entries:
```json
{
  "mcpServers": {
    "onno": {
      "command": "onno",
      "args": ["mcp", "--agent", "Antigravity"]
    }
  }
}
```

### Generic MCP Client
Add a stdio MCP server entry:
- **Name:** `onno`
- **Transport:** `stdio`
- **Command:** `onno`
- **Args:** `["mcp"]`

If the client requires a reload/restart to pick up new MCP servers, tell the user clearly.

---

## Step 6 — Verify with One Read-Only Call

Run **one** read-only MCP call to confirm the connection works:
- Call `get_skill` (or `list_dir` with `path: "/"`).
- Do **not** create or modify any files during setup verification.

---

## Step 7 — Report & Suggest Next Steps

Tell the user concisely:
1. What was detected (OS/arch, host vs joined PC, AI client).
2. What was reused vs installed/configured (including the hub address reported by Onno).
3. That the read-only verification succeeded.
4. Give three example requests they can try right away:
   - *"List the files in my Onno drive and summarize what's in `/notes`."*
   - *"Create `/notes/meeting-summary.md` with today's action items."*
   - *"Search my Onno drive for `budget` and compare the latest two versions."*

---

## Reference: Common Tasks & Fixes

### Mounting Onno as a Virtual Drive (Optional)
- Mounting is optional at first run.
- **Windows**: Requires WinFsp (admin rights needed once to install WinFsp), then run `onno mount O:`.
- **Linux**: Requires `fuse3`, then run `onno mount ~/OnnoDrive`.
- **macOS**: Uses built-in loopback NFSv3 (no kernel extension; experimental / live mount `UNVERIFIED`), run `onno mount ~/OnnoDrive`.
- Unmount cleanly with `onno unmount`.

### Adding Another PC
- On the **host PC**: turn on sharing in the Web UI (or `onno share lan` / `onno share tailscale` / `onno share domain`), then create an invite in the Web UI (**Add a person or PC**) or run `onno invite --name "Laptop" --folder / --access write`.
- On the **other PC**: run the single copy-paste command the host gives you (`onno join ...`). Confirm the host name, then click **Approve** on the host PC.

### Update & Uninstall
- **Update**: `onno upgrade` (verifies SHA-256 checksum before replacing the binary).
- **Uninstall**: `onno uninstall` (stops services, unmounts drives, keeps your files unless `--purge-data` is passed).

### Failure Fixes
- **`onno` not found after install**: restart your terminal or add `~/.local/bin` (macOS/Linux) or `%LOCALAPPDATA%\Programs\onno` (Windows) to `PATH`.
- **Hub unreachable (`connection refused`)**: run `onno setup` on the host PC, or check `onno status` on a joined PC (synced files stay usable offline and upload when the host returns).
- **Self-signed TLS pin error on a joined PC**: re-copy the invite command with `--pin <sha256>` from the host PC.
- **Permission denied (`403`)**: check this agent's or device's folder grants in the host Web UI under **Sharing & Devices**.
- **Web UI closed / need a fresh link**: run `onno open` to open the Web UI with a fresh single-use link.
