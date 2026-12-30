# Installing & Running Onno

Onno ships as a single static Go binary (`onno`, `CGO_ENABLED=0`) containing the hub server, embedded Web UI, desktop sync daemon, virtual drive mounter, CLI, and MCP stdio bridge.

> **Important limitation (no POSIX locking)**: Onno provides **eventual file-level sync**, not POSIX file locking or live database hosting. Do not place active SQLite/Postgres data directories or live VM disk images inside a synced or mounted Onno folder.

---

## 1. One-Command Installation

Every installer verifies the downloaded binary's SHA-256 digest against `SHA256SUMS` before installing and aborts on any mismatch.

### Linux & macOS (`amd64`, `arm64`)
```sh
curl -fsSL https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.sh | sh
```
Optional flags:
- `--with-mount-deps`: installs `fuse3` on Linux (macOS uses built-in loopback NFSv3 with zero extra dependencies).
- `--install-dir <dir>`: overrides default `~/.local/bin`.
- `--version <vX.Y.Z>`: pins a specific release version.

### Windows (`amd64`, `arm64`)
```powershell
irm https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.ps1 | iex
```
Or download `scripts/install.ps1` and run:
```powershell
.\scripts\install.ps1 -WithMountDeps
```
`-WithMountDeps` installs **WinFsp** (`winget install -e --id WinFsp.WinFsp`), used under the **WinFsp FLOSS Exception** (compatible with Onno's Apache-2.0 licence) solely for `onno mount`.

### Docker Hub (Multi-Arch `linux/amd64`, `linux/arm64`)
```sh
docker build -t onno:local .
docker run -d \
  --name onno-hub \
  -p 8443:8443 \
  -v onno-data:/data \
  onno:local
```
- By default, the container serves the Hub HTTPS API, MCP Streamable HTTP (`/mcp`), and embedded Web UI on port `8443` with **self-signed TLS** (persisting its ECDSA key in `/data/certs/hub.key` so client SPKI pins survive restarts).
- Built-in `HEALTHCHECK` probes `https://127.0.0.1:8443/api/v1/health` via `onno healthcheck --insecure` (loopback-only).
- On first launch, check container logs (`docker logs onno-hub`) for the one-time initial setup code and TLS SPKI fingerprint.

#### Running Docker Behind a Reverse Proxy (Caddy / Nginx / Traefik)
If a TLS-terminating reverse proxy runs in front of Onno on a private Docker network (do **not** publish port `8080` publicly to `0.0.0.0`):
```sh
docker run -d \
  --name onno-hub \
  --network proxy-net \
  -p 127.0.0.1:8080:8080 \
  -v onno-data:/data \
  onno:local \
  hub --listen 0.0.0.0:8080 --behind-proxy --allow-insecure-http \
      --trusted-proxies 127.0.0.1/32,172.16.0.0/12 --data-dir /data
```
When running directly on a host (non-Docker) behind a local reverse proxy, bind strictly to loopback without `--allow-insecure-http`:
```sh
onno hub --listen 127.0.0.1:8080 --behind-proxy --trusted-proxies 127.0.0.1/32,::1/128
```

---

## 2. Unsigned Binaries: macOS Gatekeeper & Windows SmartScreen

Onno is an open-source project and does **not** purchase paid OS code-signing certificates. Always verify the binary's SHA-256 checksum against `SHA256SUMS` before running.

### Windows SmartScreen
When downloading `onno-windows-amd64.exe` or `onno-windows-arm64.exe` through a web browser (which attaches a Mark-of-the-Web `Zone.Identifier` stream), Windows Defender SmartScreen displays:

> **"Windows protected your PC — Microsoft Defender SmartScreen prevented an unrecognized app from starting. Running this app might put your PC at risk."** (`Publisher: Unknown publisher`)

**Workarounds:**
1. **Recommended**: Use `scripts/install.ps1`, which verifies SHA-256 and runs `Unblock-File` automatically.
2. **Manual GUI**: Click **More info** -> verify the filename and SHA-256 against `SHA256SUMS` -> click **Run anyway**.
3. **Manual PowerShell**:
   ```powershell
   Get-FileHash .\onno-windows-amd64.exe -Algorithm SHA256
   Unblock-File -Path .\onno-windows-amd64.exe
   ```

### macOS Gatekeeper
When downloading `onno-darwin-arm64` or `onno-darwin-amd64` through a web browser (which sets the `com.apple.quarantine` extended attribute), macOS displays:
- **macOS 13–14**: **"“onno” cannot be opened because the developer cannot be verified."**
- **macOS 15 (Sequoia)**: **"“onno” Not Opened — Apple could not verify “onno” is free of malware that may harm your Mac or compromise your privacy."**

**Workarounds:**
1. **Recommended**: Use `scripts/install.sh` (`curl` downloads do not receive `com.apple.quarantine`, and the script clears it if present).
2. **Manual Terminal**:
   ```sh
   shasum -a 256 ./onno-darwin-arm64
   xattr -d com.apple.quarantine ./onno-darwin-arm64
   chmod +x ./onno-darwin-arm64
   ```
3. **System Settings GUI**: Open **System Settings -> Privacy & Security -> Security**, find the blocked `onno` notice, and click **Open Anyway**.

---

## 3. Mount Dependencies (`onno mount`)

| OS | Driver | Prerequisite | Elevation |
| :--- | :--- | :--- | :--- |
| **Linux** (`amd64`, `arm64`) | FUSE3 (`/dev/fuse`) | `sudo apt-get install -y fuse3` or `sudo dnf install -y fuse3` | One-time `sudo` for `fuse3`; `onno mount` runs unelevated |
| **macOS** (`arm64`, `amd64`) | Loopback NFSv3 (no kext, experimental) | None (built into macOS 13+; live mount `UNVERIFIED`) | None |
| **Windows** (`amd64`, `arm64`) | WinFsp DLL (FLOSS exception) | `winget install -e --id WinFsp.WinFsp` | One-time UAC for WinFsp MSI; `onno mount` runs unelevated |

If you prefer not to install a virtual filesystem driver, `onno sync` provides a standard local sync folder on all platforms with zero kernel dependencies.

---

## 4. Auto-Start OS Services

Onno registers native user-level auto-start services that survive reboots:
- **Linux**: systemd user unit (`~/.config/systemd/user/onno-<role>.service`, or `/etc/systemd/system/...` with `--system`)
- **macOS**: LaunchAgent plist (`~/Library/LaunchAgents/io.onno.<role>.plist`)
- **Windows**: Scheduled Task XML (`%LOCALAPPDATA%\onno\services\onno-<role>.xml`, registered via `schtasks` on logon with `LeastPrivilege`)

```sh
# Hub server auto-start
onno hub install-service --listen 127.0.0.1:8443 --data-dir ~/.onno
onno hub uninstall-service

# Connect machine + register sync daemon auto-start
onno connect https://hub.example.com --code <10-min-code> --install-service

# Register virtual drive mount auto-start
onno mount ~/OnnoDrive --install-service
```

---

## 5. Backups to a Cloud-Synced Folder (Google Drive, OneDrive, iCloud, Dropbox)

Onno does **not** include a proprietary Google Drive storage backend. Instead, keep your drive on local disk (or S3) and save consistent, hash-verified backups directly into any cloud-synced desktop folder:

```sh
# Pause GC, take a consistent SQLite VACUUM INTO snapshot + all referenced blobs:
onno backup "$HOME/Google Drive/Backups/onno-2026-12-27"

# Windows PowerShell example (OneDrive or Google Drive desktop folder):
onno backup "$env:USERPROFILE\Google Drive\Backups\onno-2026-12-27"
```

### Restoring from a Cloud-Synced Backup
Make sure the cloud client has finished downloading the backup folder locally, then run:
```sh
onno restore "$HOME/Google Drive/Backups/onno-2026-12-27" --data-dir ~/.onno
```
`onno restore` verifies every chunk and file SHA-256 hash before completing (failing cleanly if any file is corrupted or incomplete) and rotates the hub `instance_id` so connected devices rescan safely.

---

## 6. Upgrading & Uninstalling

### Upgrade (SHA-256 Verified)
```sh
onno upgrade
# Or pin a version / custom mirror:
onno upgrade --version v0.2.0
```
`onno upgrade` downloads `SHA256SUMS` and the target binary, verifies the exact SHA-256 digest before touching the existing executable (aborting immediately on mismatch), swaps the binary atomically, and restarts any installed Onno services.

### Uninstall (Preserves Data by Default)
```sh
# Stops services, unmounts active drives, removes binary & service files.
# Keeps ~/.onno data and synced files intact:
onno uninstall

# Permanently remove hub data, client config, and mount cache as well:
onno uninstall --purge-data
```

---

## 7. Verification Status (Verified vs. `UNVERIFIED` Targets)

Verified live on real hosts/containers (details in `state.md`):
- Windows WinFsp (`amd64`): live `O:\` drive-letter mount (PowerShell, Explorer `Shell.Application CopyHere`, `robocopy`, `vim.exe`, offline/reconnect, 10 GiB streaming with `147.50 MiB <= 256 MiB` peak OS RSS)
- Linux FUSE3 (`amd64`): live `/dev/fuse` + `fusermount3` mount in WSL2 `Ubuntu-22.04` (read, mkdir, write, `cp`, `cat`, `ls`, rename, delete, offline uncached `EIO`, offline write + reconnect flush)
- Docker container (`Dockerfile`): live `docker build` + `docker run` with default self-signed TLS on `:8443` and loopback healthcheck
- Public website (`https://obhisaysavi.github.io/Onno/`), Windows `scripts/install.ps1` (`v0.1.1` SHA-256 verified), `onno mcp` stdio JSON-RPC (12 tools), and full Playwright desktop + phone Web UI suite

Still `UNVERIFIED` locally (tracked explicitly in `state.md`):
- Live desktop AI IDE paste flow (`Antigravity`, `OpenCode`, `Claude Code`, `Codex`, `Cursor` GUI sessions — stdio JSON-RPC verified)
- Live `onno share tailscale`, `onno share domain` (Let's Encrypt), real second physical PC over LAN, and physical iOS/Android QR scan
- macOS loopback NFSv3 live `/sbin/mount_nfs` execution (implemented & cross-compiled; queued in CI `macos-nfs-mount` job)
- Live macOS Gatekeeper dialog and macOS LaunchAgent / Linux systemd / Windows Scheduled Task live reboot tests
- Windows `arm64` and Linux `arm64` runtime execution
- External Garage / SeaweedFS live S3 server and 2 vCPU / 2 GB Linux cgroup container benchmark
