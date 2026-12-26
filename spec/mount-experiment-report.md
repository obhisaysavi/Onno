# Pre-Build Risk Experiment Report (`T-02`)

- **Date**: 2026-12-26
- **Branch**: `feat/t02-mount-experiment`
- **Host Environment**: Windows (`windows/amd64`, Go `1.24.2`, `CGO_ENABLED=0`, no `gcc`) + WSL2 (`Ubuntu-22.04`, Linux `6.6.87.2-microsoft-standard-WSL2 x86_64`, `/dev/fuse`, `fusermount3 3.10.5`)
- **Isolated Module**: `experiments/mount-gate` (`github.com/onno-drive/onno/experiments/mount-gate`, `modernc.org/sqlite v1.36.1`; root `go.mod` unmodified)

---

## 1. Executive Summary & Go/No-Go Decision

| Gate | Requirement (`spec/07` §1) | Measured Result | Decision |
| :--- | :--- | :--- | :--- |
| **FTS5 `trigram` (50 MiB)** | `modernc.org/sqlite` supports `tokenize='trigram'`; substring, code, non-English exact match; DB ratio `<= 4.0x` | SQLite `3.49.1` (`ENABLE_FTS5=true`), **6/6 queries PASS** (0.62–2.47 ms), ratio **`2.859x`** (`143.00 MiB / 50.02 MiB`) | **GO** |
| **Pure-Go VFS Model + 100-Op Harness** | 100 sequential ops: mount, cached/uncached reads, offline uncached `EIO`, persistent offline writeback + flush, `ENOSPC` reserve guard, clean unmount | **PASS** on `windows/amd64` (100/100 ops) and WSL2 `linux/amd64` (100/100 ops); `CGO_ENABLED=0` cross-builds PASS on all 6 OS/arch targets | **GO** |
| **Linux FUSE3 (`amd64` / `arm64`)** | `CGO_ENABLED=0` feasible; `/dev/fuse` + `fusermount3` verified | `/dev/fuse` (`O_RDWR`) + `fusermount3 3.10.5` verified on WSL2 `linux/amd64`; live kernel FUSE3 mount (`go-fuse/v2`) deferred to `T-08` dep approval (`UNVERIFIED` live mount) | **CONDITIONAL GO** (verify live mount in `T-08`) |
| **macOS Loopback NFSv3 (`arm64` / `amd64`)** | No kext; `CGO_ENABLED=0` feasible | Cross-builds cleanly with `CGO_ENABLED=0`; no macOS host available locally (`UNVERIFIED` live mount) | **CONDITIONAL GO** (verify on macOS runner in `T-08`) |
| **Windows WinFsp (`amd64` / `arm64`)** | `CGO_ENABLED=0` feasible; FLOSS exception Apache-2.0 compatible | `syscall.NewLazyDLL` probe compiles cleanly with `CGO_ENABLED=0` for `amd64` & `arm64`; WinFsp FLOSS exception **compatible** with Apache-2.0; WinFsp DLL not installed on this host & no `arm64` host (`UNVERIFIED` live mount) | **CONDITIONAL GO** (verify with WinFsp runtime in `T-08`) |
| **Unsigned Binary Audit** | Document Windows SmartScreen & macOS Gatekeeper exact behaviour & workarounds | `Get-AuthenticodeSignature` returns `Status: NotSigned`; exact prompts and user workarounds documented below | **GO** |

> **Rule reminder (`spec/01` FR-3, `spec/02` §2)**: During `T-08`, if any OS fails live kernel mount verification on its target runner, ship `onno sync` (sync-folder-only) on that OS, document clearly, and notify the user. Never fall back to WebDAV.

---

## 2. FTS5 `trigram` Benchmark (`modernc.org/sqlite`)

Executed via `CGO_ENABLED=0 go test -v -count=1 ./...` in `experiments/mount-gate` against a deterministic disposable 50 MiB mixed corpus (English prose, Go/TypeScript source code, and Japanese/Hindi/accented European UTF-8 text) in `t.TempDir()`.

### Measured Metrics
- **Driver**: `modernc.org/sqlite v1.36.1` (pure Go, `CGO_ENABLED=0`)
- **SQLite Engine Version**: `3.49.1` (`PRAGMA compile_options` confirms `ENABLE_FTS5=true`)
- **Table Definition**: `CREATE VIRTUAL TABLE docs_fts USING fts5(path, body, tokenize='trigram')` (content-bearing FTS5 table; optimized with `INSERT INTO docs_fts(docs_fts) VALUES('optimize')` + `PRAGMA wal_checkpoint(TRUNCATE)`)
- **Documents Indexed**: `1,599`
- **Raw Text Bytes**: `52,449,935` bytes (`50.02 MiB`)
- **SQLite DB File Size**: `149,946,368` bytes (`143.00 MiB`)
- **SQLite WAL File Size**: `0` bytes (after truncate checkpoint)
- **Total On-Disk Size**: `149,946,368` bytes (`143.00 MiB`)
- **Measured Index Ratio**: **`2.859x`** (pass threshold: `<= 4.000x`) — **PASS**
- **Bulk Index Time**: `83.90s` (`~610 KiB/s` single-writer pure-Go indexing — validates `spec/02` §6 requirement to index filenames synchronously and file contents asynchronously in a background worker)

### Exact-Match Query Results
| Test Case | FTS5 `MATCH` Query | Hits | Latency | Matched Sentinel Path | Result |
| :--- | :--- | :---: | :---: | :--- | :---: |
| Substring (partial word) | `"ked_upload_resump"` | 1 | `2.47 ms` | `/docs/architecture/sentinel_prose.md` | **PASS** |
| Go code identifier | `"foo_bar_baz_sentinel_42"` | 1 | `1.68 ms` | `/src/sync/sentinel_code.go` | **PASS** |
| TS identifier substring | `"resolution_token_99"` | 1 | `2.19 ms` | `/src/web/sentinel_ui.ts` | **PASS** |
| Japanese UTF-8 | `"共有ドライブ検証マーカー"` | 1 | `0.62 ms` | `/notes/i18n/sentinel_utf8.txt` | **PASS** |
| Hindi UTF-8 | `"साझा ड्राइव सत्यापन"` | 1 | `1.79 ms` | `/notes/i18n/sentinel_utf8.txt` | **PASS** |
| Accented Latin UTF-8 | `"résumé_naïve_Straße"` | 1 | `2.43 ms` | `/notes/i18n/sentinel_utf8.txt` | **PASS** |

---

## 3. Cross-OS Mount Architecture & `CGO_ENABLED=0` Verdict

### 3.1 Pure-Go 100-Op Sequential VFS Harness Results
Implemented in `experiments/mount-gate/mount_probe.go` (bounded LRU read cache, persistent JSON writeback queue on disk, local disk reserve `ENOSPC` guard, offline uncached `syscall.EIO` error, reconnect FIFO flush, clean unmount):

- **Windows (`windows/amd64`)**: `100/100` ops PASS (`cache_hits=34`, `cache_misses=25`, `offline_read_errors=10` `EIO`, `offline_queued=10`, persisted reload verified, `writebacks_flushed=10`, `clean_unmount=true`, `TestMountDiskReserveENOSPC` PASS).
- **Linux WSL2 (`linux/amd64`)**: `100/100` ops PASS (`cache_hits=34`, `cache_misses=25`, `offline_read_errors=10` `EIO`, `offline_queued=10`, `writebacks_flushed=10`, `clean_unmount=true`).

### 3.2 `CGO_ENABLED=0` Cross-Compilation Verification
All 6 target binaries of `experiments/mount-gate/cmd/mount-gate` compiled with `CGO_ENABLED=0` on this Windows host (no C compiler installed):
- `GOOS=windows GOARCH=amd64` -> `exit=0`
- `GOOS=windows GOARCH=arm64` -> `exit=0`
- `GOOS=linux GOARCH=amd64` -> `exit=0`
- `GOOS=linux GOARCH=arm64` -> `exit=0`
- `GOOS=darwin GOARCH=arm64` -> `exit=0`
- `GOOS=darwin GOARCH=amd64` -> `exit=0`

### 3.3 Per-OS Adapter Strategy, Elevation & One-Command Setup

| OS | Adapter Strategy | `CGO_ENABLED=0` Verdict | Admin / Elevation Requirement | One-Command Prerequisite / Install |
| :--- | :--- | :--- | :--- | :--- |
| **Linux** (`amd64`, `arm64`) | Direct `/dev/fuse` FUSE3 protocol (`hanwen/go-fuse/v2`, BSD-3-Clause) + `fusermount3` | **YES (`CGO_ENABLED=0`)** — pure Go speaks the Linux FUSE kernel ABI over `/dev/fuse` directly; no `libfuse` C headers or CGO required. | One-time `sudo` only if `fuse3` package is missing; `onno mount` runs unelevated via setuid `fusermount3`. | `sudo apt-get install -y fuse3` (Debian/Ubuntu) or `sudo dnf install -y fuse3` (Fedora/RHEL) |
| **macOS** (`arm64`, `amd64`) | Pure-Go loopback NFSv3 server on `127.0.0.1:<port>` (`willscott/go-nfs`, MIT) + built-in `/sbin/mount_nfs` | **YES (`CGO_ENABLED=0`)** — uses Go stdlib `net.Listen` + OS-bundled `mount_nfs`; zero kexts, zero macFUSE, zero CGO. | **None** — user-mode `mount_nfs` to a user-owned mountpoint works without `sudo` or Recovery Mode kext approvals. | None (built into macOS 13+). |
| **Windows** (`amd64`, `arm64`) | WinFsp runtime DLL (`winfsp-x64.dll` / `winfsp-a64.dll`) loaded dynamically via Go `syscall.NewLazyDLL` | **YES (`CGO_ENABLED=0`)** — if using a direct `syscall.NewLazyDLL` binding (as proven in `driver_windows.go`). Note: `billziss-gh/cgofuse` requires `CGO_ENABLED=1` and must **not** be used if keeping `CGO_ENABLED=0`. | One-time UAC admin elevation to install the WinFsp MSI kernel driver; `onno mount` runs unelevated afterward. | `winget install -e --id WinFsp.WinFsp` (or MSI with SHA-256 verification in installer) |

---

## 4. Licence Audit (WinFsp FLOSS Exception & Clean-Room Check)

- **Onno Licence**: Apache-2.0 (`LICENSE`).
- **WinFsp Licence**: GPLv3 with the **WinFsp FLOSS Exception** (`License.txt`). The WinFsp FLOSS Exception explicitly authorizes combining/linking WinFsp with derivative works licensed under OSI-approved licences listed in the exception, which **explicitly includes Apache-2.0**.
  - Onno does **not** statically link GPL code into its binary: at runtime on Windows, `onno mount` dynamically loads the user-installed `winfsp-x64.dll` / `winfsp-a64.dll` via `syscall.NewLazyDLL`.
  - If `T-12` bundles or downloads the official signed WinFsp MSI installer, the installer runs as a separate package with SHA-256 verification and attribution in `THIRD_PARTY_LICENSES.md`.
- **Experiment Dependencies (`experiments/mount-gate`)**:
  - `modernc.org/sqlite v1.36.1`: BSD-3-Clause (Apache-2.0 compatible)
  - Transitive dependencies (`modernc.org/libc`, `golang.org/x/sys`, `github.com/google/uuid`, `github.com/mattn/go-isatty`, `github.com/dustin/go-humanize`, `github.com/ncruces/go-strftime`, etc.): BSD-3-Clause / MIT (zero GPL/AGPL).
- **Root Licence Check**: `node scripts/check-licenses.mjs` -> `Checked 229 npm lockfile entries. Checked go.mod and 0 Go dependency modules. Licence check PASSED (Apache-2.0 clean-room).`

---

## 5. Unsigned Binary OS Prompt Audit

Per `spec/01` FR-17, Onno does **not** purchase paid OS code-signing certificates.

### 5.1 Windows SmartScreen Audit (Measured on Host)
Running `Get-AuthenticodeSignature` on our freshly built `CGO_ENABLED=0` Windows `amd64` binary:
```text
Path                   : C:\Users\aviroop\AppData\Local\Temp\onno-t02-bin\mount-gate-win-amd64.exe
Status                 : NotSigned
StatusMessage          : The file C:\Users\aviroop\AppData\Local\Temp\onno-t02-bin\mount-gate-win-amd64.exe is not
                         digitally signed.
SignerCertificate      :
TimeStamperCertificate :
```
- **Observed/Expected Windows Prompt (when downloaded via browser with Mark-of-the-Web `Zone.Identifier` ADS)**:
  - Microsoft Defender SmartScreen displays: **"Windows protected your PC — Microsoft Defender SmartScreen prevented an unrecognized app from starting. Running this app might put your PC at risk."** (`Publisher: Unknown publisher`).
- **Honest User Workarounds (to document in `docs/install.md`)**:
  1. **GUI**: Click **"More info"** -> verify the filename and SHA-256 checksum against the release `SHA256SUMS` -> click **"Run anyway"**.
  2. **PowerShell (recommended via one-command installer)**: The official install script downloads the binary, verifies its SHA-256 checksum, and runs `Unblock-File -Path "$env:LOCALAPPDATA\Programs\onno\onno.exe"` to clear the Mark-of-the-Web stream cleanly.

### 5.2 macOS Gatekeeper Audit (`UNVERIFIED` live on macOS; documented standard macOS 13–15 behaviour)
- **Expected macOS Prompt (unsigned binary downloaded via browser with `com.apple.quarantine` xattr)**:
  - macOS 13–14: **"“onno” cannot be opened because the developer cannot be verified."**
  - macOS 15 (Sequoia): **"“onno” Not Opened — Apple could not verify “onno” is free of malware that may harm your Mac or compromise your privacy."**
- **Honest User Workarounds (to document in `docs/install.md`)**:
  1. **Terminal (recommended via `curl` installer)**: Binaries downloaded via `curl` do not receive the `com.apple.quarantine` xattr; if downloaded via browser, verify SHA-256 and run `xattr -d com.apple.quarantine ./onno`.
  2. **System Settings GUI**: Open **System Settings -> Privacy & Security -> Security**, locate the blocked `onno` notice, and click **"Open Anyway"**.

---

## 6. Explicit `UNVERIFIED` Targets Matrix

| Target Platform / Check | Status | Reason Not Verified on This Host | Exact Verification Command on Target Host |
| :--- | :---: | :--- | :--- |
| **Linux FUSE3 live kernel mount** (`amd64` / `arm64`) | `UNVERIFIED` | Docker Desktop daemon not running on host; WSL2 has `/dev/fuse` + `fusermount3 3.10.5` (probed PASS), but live `go-fuse/v2` mount awaits `T-08` dependency approval. | `CGO_ENABLED=0 go test -v ./internal/mountfs/...` on Linux with `/dev/fuse` & `fusermount3` |
| **macOS loopback NFSv3 live mount** (`arm64` / `amd64`) | `UNVERIFIED` | No macOS host/runner available locally (`CGO_ENABLED=0` cross-build PASSED). | `CGO_ENABLED=0 go test -v ./internal/mountfs/...` on macOS 13+ |
| **Windows WinFsp live mount (`amd64`)** | `UNVERIFIED` | WinFsp runtime DLL (`C:\Program Files (x86)\WinFsp\bin\winfsp-x64.dll`) not installed on this host (`syscall.NewLazyDLL` probe compiled with `CGO_ENABLED=0`). | `winget install -e --id WinFsp.WinFsp` then `go test -v ./experiments/mount-gate/...` |
| **Windows WinFsp live mount (`arm64`)** | `UNVERIFIED` | No Windows `arm64` hardware/runner available locally (`CGO_ENABLED=0` `windows/arm64` cross-build PASSED). | `winget install -e --id WinFsp.WinFsp` on Windows `arm64` then `go test -v ./internal/mountfs/...` |
| **macOS Gatekeeper live prompt** | `UNVERIFIED` | No macOS host available locally. | Download release binary via Safari on macOS 13+ and record dialog text |

---

## 7. Reproducible Command Logs

### 7.1 `go test -v -count=1 ./...` (`experiments/mount-gate`, Windows `amd64`, `CGO_ENABLED=0`)
```text
=== RUN   TestFTS5Trigram50MiB
    fts5_bench_test.go:15: SQLite version: 3.49.1 (ENABLE_FTS5=true)
    fts5_bench_test.go:16: Corpus: 1599 docs, raw=52449935 bytes (50.02 MiB)
    fts5_bench_test.go:17: Disk: db=149946368 bytes (143.00 MiB), wal=0 bytes, total=149946368 bytes (143.00 MiB)
    fts5_bench_test.go:21: Index ratio: 2.859x (threshold <= 4.000x), index time: 1m23.9027083s
    fts5_bench_test.go:30: Query substring_partial_word         | hits=1 | latency=2.47ms | sample=/docs/architecture/sentinel_prose.md | pass=true
    fts5_bench_test.go:30: Query code_identifier_go             | hits=1 | latency=1.68ms | sample=/src/sync/sentinel_code.go | pass=true
    fts5_bench_test.go:30: Query code_identifier_ts_substring   | hits=1 | latency=2.19ms | sample=/src/web/sentinel_ui.ts | pass=true
    fts5_bench_test.go:30: Query non_english_japanese           | hits=1 | latency=0.62ms | sample=/notes/i18n/sentinel_utf8.txt | pass=true
    fts5_bench_test.go:30: Query non_english_hindi              | hits=1 | latency=1.79ms | sample=/notes/i18n/sentinel_utf8.txt | pass=true
    fts5_bench_test.go:30: Query non_english_accents            | hits=1 | latency=2.43ms | sample=/notes/i18n/sentinel_utf8.txt | pass=true
--- PASS: TestFTS5Trigram50MiB (86.12s)
=== RUN   TestMount100OpHarness
    mount_probe_test.go:15: Host: windows/amd64 | ops=100 | hits=34 misses=25 | offlineErrs=10 | queued=10 flushed=10 | cleanUnmount=true
    mount_probe_test.go:18: Driver probe: driver=WinFsp (winfsp-x64.dll) available=false cgo=false detail=WinFsp runtime DLL not installed (checked [C:\Program Files (x86)\WinFsp\bin\winfsp-x64.dll C:\Program Files\WinFsp\bin\winfsp-x64.dll]); syscall.NewLazyDLL probe compiled cleanly with CGO_ENABLED=0
--- PASS: TestMount100OpHarness (0.06s)
=== RUN   TestMountDiskReserveENOSPC
--- PASS: TestMountDiskReserveENOSPC (0.01s)
PASS
ok  	github.com/onno-drive/onno/experiments/mount-gate	102.428s
```

### 7.2 Linux WSL2 `mount-gate -mount` (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`)
```json
{
  "os": "linux",
  "arch": "amd64",
  "total_ops": 100,
  "cache_hits": 34,
  "cache_misses": 25,
  "offline_read_errors": 10,
  "offline_queued": 10,
  "writebacks_flushed": 10,
  "clean_unmount": true,
  "driver_probe": {
    "os": "linux",
    "arch": "amd64",
    "driver": "FUSE3 (/dev/fuse)",
    "available": true,
    "cgo_enabled": false,
    "detail": "/dev/fuse accessible (O_RDWR); fusermount3 version: 3.10.5"
  }
}
```
