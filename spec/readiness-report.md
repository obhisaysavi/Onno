# Onno — Release Readiness & Verification Report (T-13)

**Date**: 2026-12-27  
**Branch**: `feat/t13-acceptance-scale-signoff`  
**Licence**: Apache-2.0 (clean-room; WinFsp FLOSS exception for Windows `onno mount` only)  

---

## 1. Acceptance Scenarios (`spec/01-product.md` §2)

All 6 required end-to-end acceptance scenarios were executed against a live Onno hub (`internal/httpapi`), real MCP Streamable HTTP clients, real `internal/syncengine` clients, and real Playwright Chromium browsers (`desktop` `1440×900` and `phone` `390×844`).

| # | Scenario | Test Proof | Result | Measured Evidence |
| :- | :--- | :--- | :--- | :--- |
| **1** | **Agent-to-agent-to-human handoff** | `tests/e2e/acceptance_test.go` (`TestScenario1_AgentToAgentToHumanHandoff`) | **PASS** | `Claude Code` wrote `/handoff/research.md` via MCP (`rev 1: agent/Claude Code`); `Codex` read it & wrote `/handoff/draft.md` (`rev 1: agent/Codex`); human `alice` synced & edited on `ThinkPad` (`rev 2: person/alice@ThinkPad`). |
| **2** | **Cross-OS / LAN machine sync `<= 5s`** | `tests/e2e/acceptance_test.go` (`TestScenario2_CrossOSLANMachineSyncUnder5s`) | **PASS** | `81,760`-byte (`<= 100 KiB`) file propagated `A → B` in **`316.1 ms`** and `B → A` in **`126.8 ms`** (SLA `<= 5,000 ms`). |
| **3** | **Scoped cloud agent (1h RW on `/jobs/run-42`)** | `tests/e2e/acceptance_test.go` (`TestScenario3_ScopedCloudAgent`) | **PASS** | Read/write inside `/jobs/run-42` succeeded over MCP Streamable HTTP; `list_dir`, `read_file`, and `search_files` outside scope denied with zero leakage; 1h expiry & immediate revocation both returned `HTTP 401`. |
| **4** | **Offline conflict survival** | `tests/e2e/acceptance_test.go` (`TestScenario4_OfflineConflictSurvival`) | **PASS** | Non-overlapping edits auto-merged cleanly on both clients while preserving both pre-merge revisions (`4` revisions in history); overlapping edits preserved canonical file + conflict copy (`doc.conflict-*.txt`) and flagged unresolved conflict on hub with zero silent data loss. |
| **5** | **Agent overwrite & delete recovery** | `tests/e2e/acceptance_test.go` (`TestScenario5_AgentOverwriteAndDeleteRecovery`) + `web/e2e/t10.spec.ts` | **PASS** | Agent MCP overwrite restored to rev 1 via `POST /api/v1/files/restore`; agent MCP delete restored from trash via HTTP API & Web UI cleanly with exact original bytes. |
| **6** | **Mobile quick edit (`390×844`)** | `web/e2e/t10.spec.ts` (`phone` project, `390×844`) | **PASS** | Playwright `phone` viewport opened agent-authored Markdown report, edited inline, saved cleanly, and passed `axe-core` WCAG 2.1 AA with `0` violations. |

---

## 2. Performance & Scale Envelope (`spec/02-architecture.md` §8, `spec/07-testing.md` §5)

### 2.1 100,000-File Scale Envelope Benchmark
- **Command**: `ONNO_RUN_SCALE=1 go test -v -count=1 -timeout 10m -run TestScaleEnvelope100kFiles ./tests/e2e`
- **Dataset**: **100,000 files** across 100 directories (`1,000` files/dir) + FTS5 trigram index seeded in disposable SQLite WAL store.
- **Workload**: **50 concurrent clients** (40 device + 10 agent tokens) running a mixed workload (35% `GET /entries`, 25% `GET /files/meta`, 25% `GET /search` FTS5, 15% chunked small-file writes) for `15.888 s`.
- **Real Bottleneck Caught & Fixed**: Initial benchmark run surfaced **`p95 = 862.181 ms`** (`FAIL` vs `< 500 ms` target) caused by `DELETE FROM entries_fts WHERE entry_id = ?` performing an `O(N)` full FTS5 table scan over 100,000 rows (`entry_id` is `UNINDEXED`). Adding schema migration v4 (`fts_rowid_map(entry_id PRIMARY KEY, fts_rowid)`) converted FTS5 upserts/deletes to `O(log N)` rowid lookups (`internal/store/migrations.go`, `internal/store/search.go`).
- **Post-Fix Results**:
  - **Total Ops / Throughput**: **`830` ops (`52.2 ops/s`)** — target `>= 20 ops/s` (**PASS**)
  - **Latency**: **`p50 = 15.259 ms`**, **`p95 = 64.184 ms`**, **`p99 = 123.138 ms`** — target `p95 < 500 ms` (**PASS**)
  - **`SQLITE_BUSY` Errors**: **`0`** — target `0` (**PASS**)
  - **OOM / Unexpected Errors**: **`0`** — target `0` (**PASS**)

### 2.2 10 GiB Single-File Streaming RSS Benchmark
- **Command**: `ONNO_RUN_10GIB=1 go test -v -count=1 -timeout 15m -run TestStream10GiBRSS ./tests/e2e`
- **Payload**: Real **`10 GiB`** (`10,737,418,240` bytes = `2,560` unique `4 MiB` chunks, zero dedup shortcut) uploaded via `POST /api/v1/uploads` -> `PUT /chunks/:index` -> `POST /commit` and downloaded via streaming `GET /api/v1/files/content` with full SHA-256 verification. Disposable temp dir deleted immediately on completion.
- **Results**:
  - **10 GiB Upload**: `4m5.844s` (`41.7 MiB/s`, including commit-time whole-file SHA-256 verification)
  - **10 GiB Download**: `43.403s` (`235.9 MiB/s`)
  - **Peak OS WorkingSet RSS** (hub + client combined in-process via Windows `GetProcessMemoryInfo`): **`145.02 MiB`** — target `<= 256.00 MiB` (**PASS**)
  - **Peak Go `HeapAlloc`**: **`123.11 MiB`** (**PASS**)

### 2.3 LAN Propagation SLA
- **Target**: `<= 100 KiB` file edit propagates Device A → Device B in `<= 5 seconds`.
- **Measured**: `81,760`-byte file propagated in **`316.1 ms`** (`A → B`) and **`126.8 ms`** (`B → A`) (**PASS**).

---

## 3. Security, Web UI, Accessibility & Licence Verification

| Check | Command / Suite | Result |
| :--- | :--- | :--- |
| **Go Static Analysis** | `golangci-lint run ./cmd/... ./internal/... ./web ./tests/...` | **PASS** (`0` issues) |
| **Full Go Test Suite (incl. adversarial security suites)** | `go test -p 1 -count=1 ./cmd/... ./internal/... ./web ./tests/...` | **PASS** (`12/12` packages, all unit/integration/adversarial/E2E tests green) |
| **Frontend Lint, Typecheck & Build** | `cd web && npm run lint && npm run typecheck && npm run build` | **PASS** (`0` ESLint errors, `0` `tsc` errors, `web/dist` embedded cleanly) |
| **Playwright E2E + `axe-core` WCAG 2.1 AA** | `cd web && npm run test:e2e` (`desktop` `1440×900` + `phone` `390×844`) | **PASS** (`6/6` passed: `t09`, `t10`, `t11` × desktop & phone; `0` WCAG 2.1 AA violations; XSS isolation, HTML/SVG source-only preview, `409` diff, one-time token hygiene) |
| **Clean-Room Licence Audit** | `node scripts/check-licenses.mjs` + `node --test scripts/check-licenses.test.mjs` | **PASS** (`242` npm lockfile entries + `27` Go modules verified Apache-2.0 compatible; `7/7` licence guard regression tests pass) |

### Security Checklist Highlights (`spec/05-security.md`, `spec/07-testing.md` §4)
- First-run one-time setup code enforced; Argon2id (`64 MiB`, `3`, `4`) bounded by concurrency semaphore; progressive login slowdown (`1s → 30s` after 5 failures); password change invalidates other sessions.
- Opaque `onno_...` bearer tokens stored as SHA-256 hashes only, shown once, never logged; privilege ceiling & immediate revocation/expiry enforced across HTTP, SSE, and MCP streams.
- Permanent trash delete / empty trash restricted strictly to `admin` web sessions (`403` for all bearer tokens).
- Access-controlled CAS deduplication (zero dedup oracle; no chunk-by-hash read endpoint); `X-Content-Type-Options: nosniff`, HTML/SVG source-only preview + `Content-Disposition: attachment` download, Markdown sanitizer, bundled PDF.js (`enableScripting: false`).
- All 11 MCP tools carry the verbatim prompt-injection untrusted-data warning, enforce `256 KiB` read/response caps and `4 MiB` write caps, and enforce strict folder-scope predicates before `LIMIT`.

---

## 4. Honest List of `UNVERIFIED` Targets

Per `AGENTS.md` and `spec/01-product.md` FR-16, every target that has NOT yet been executed live on real hardware/CI is explicitly recorded as **`UNVERIFIED`** (no targets weakened).
*(Note: Windows WinFsp `amd64` live drive-letter + 10 GiB `147.50 MiB` OS RSS, Linux FUSE3 `amd64` live mount + offline `EIO` in WSL2 `Ubuntu-22.04`, Linux `golang:1.24` Docker `go test -race`, and live Docker self-signed TLS container startup have since been **VERIFIED**; see `state.md`.)*

1. **Constrained 2 vCPU / 2 GB RAM Linux cgroup container for Scale Benchmark**: `UNVERIFIED` locally (100,000-file / 50-client / 52.2 ops/s benchmark verified live on local Windows host with `p95 = 64.184 ms`).
2. **Local Windows `go test -race`**: `UNVERIFIED` locally (no `gcc`/CGO toolchain installed on Windows host; Linux `golang:1.24` `-race` verified PASS, Windows `-race` configured in `.github/workflows/ci.yml`).
3. **macOS loopback NFSv3 live mount & macOS Gatekeeper live prompt**: `UNVERIFIED` until `macos-nfs-mount` CI job or a real macOS host runs it (cross-compiled `darwin/arm64` with `0` lint issues; `onnoBillyFS` 300 MiB O(1) range-streaming verified at `119.71 MiB <= 256 MiB` peak OS RSS).
4. **Windows `arm64` and Linux `arm64` runtime execution**: `UNVERIFIED` (`CGO_ENABLED=0` cross-builds verified; no `arm64` host).
5. **External Garage / SeaweedFS live S3 server**: `UNVERIFIED` locally (SigV4 S3 proxy, LRU cache, and SHA-256 corruption detection verified against in-process SigV4 S3 server).
6. **Live OS reboot service activation (systemd / launchd / Windows Task Scheduler)**: `UNVERIFIED` locally (generated unit/plist/XML verified in `t.TempDir()`, including `Msxml2.DOMDocument.6.0` XML validation).
7. **Cross-OS physical LAN (Windows → Linux) & real mobile devices (iOS Safari / Android Chrome)**: `UNVERIFIED` on separate physical hardware (verified on loopback LAN with live `syncengine` clients and Playwright Chromium `390×844` mobile viewport).
8. **Remote GitHub Actions CI run logs**: `UNVERIFIED` locally until observed on GitHub (`avirooppal/Onno` is private and `gh` CLI is not installed locally).
