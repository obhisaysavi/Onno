# Onno — Project State Ledger

> **First file every new agent must read.** Update this file whenever you claim a ticket, record a decision, hit a blocker, or finish verification. Follow all rules in [AGENTS.md](AGENTS.md).

## Current Status
- **Phase**: `T-01` through `T-05` verified and signed off by independent reviewers (`PASS`). `T-06` (MCP), `T-07` (Sync Engine), and `T-09` (Frontend Shell & Files Browser) are now unblocked and can run in parallel worktrees.
- **Next Action**: Confirm merge of `feat/t05-history-merge-search` into `main` (and push to `origin`) and approval to add `github.com/fsnotify/fsnotify` (BSD-3-Clause) for `T-07`, then launch `T-06`, `T-07`, and `T-09` in parallel.
- **Active Blockers**: Awaiting user approval to merge `feat/t05-history-merge-search` into `main` and add `fsnotify` for `T-07`.
- **Unverified Platforms/Targets**:
  - Local Windows `go test -race` (`UNVERIFIED` locally: no `gcc` on host; enabled in `.github/workflows/ci.yml` matrix).
  - Linux FUSE3 live kernel mount (`UNVERIFIED` in `T-02`: WSL2 `/dev/fuse` + `fusermount3 3.10.5` probed available; live mount deferred to `T-08`).
  - macOS loopback NFSv3 live mount & macOS Gatekeeper live prompt (`UNVERIFIED`: no macOS runner on host).
  - Windows WinFsp `amd64` live mount (`UNVERIFIED`: `CGO_ENABLED=0` DLL loader compiles; WinFsp runtime DLL not installed on host).
  - Windows WinFsp `arm64` live mount (`UNVERIFIED`: no Windows `arm64` runner on host).
  - External Garage/SeaweedFS live S3 server (`UNVERIFIED` locally: Docker daemon not running; S3 SigV4 proxy + LRU cache + corruption detection verified against in-process SigV4 S3 server).

## Approved Decisions
| Date | Decision | Reference |
| :--- | :--- | :--- |
| 2026-12-26 | Licence is Apache-2.0; clean-room from BearDrive (AGPL-3.0); WinFsp FLOSS exception only for Windows `onno mount`. | `spec/01-product.md` |
| 2026-12-26 | UI Design Direction selected: **Direction 1 — Toast & Ink** (warm editorial tactile paper, crust-tab sheets, dashed MCP agent stamps, hand-drawn cat-in-toast logo). | `spec/06-ui-design.md`, `design-inspirations/01-toast-and-ink.html` |
| 2026-12-26 | Pre-build mount + FTS5 trigram experiment (`T-02`) runs immediately after scaffolding (`T-01`) and gates `T-08`. | `spec/implementation-plan.md` |
| 2026-12-26 | User approved git init, local Go + `golangci-lint` install, and `T-01` MIT/ISC/Apache-2.0 npm scaffolding deps. | Chat approval |
| 2026-12-26 | User approved merging `T-01` to `main`, remote `origin` (`https://github.com/avirooppal/Onno.git`), and BSD-3-Clause Go deps (`modernc.org/sqlite`, `golang.org/x/crypto`, `golang.org/x/text`, `github.com/google/uuid`). | Chat approval |

## Ticket Ledger
Status values: `todo` | `in-progress` | `in-review` | `done` | `blocked`

| Ticket | Title | Type | Status | Owner | Branch | Blockers | Proof of Completion |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **T-01** | Repo Scaffolding, Linting, Test Harness & CI | Scaffolding | `done` | `builder-t01` | `feat/t01-scaffolding` (merged `af63f6c`) | None | Commit `9d072d5`: `CGO_ENABLED=0 go build`, `golangci-lint` 0 issues, `go test` PASS, `web` lint/tsc/build PASS, `check-licenses` 7/7 PASS. Reviewer: **PASS**. |
| **T-02** | Pre-Build Risk Experiment: Cross-OS Mount, FTS5 Trigram & Unsigned Binary Audit | Spike / Gate | `done` | `builder-t02` | `feat/t02-mount-experiment` (merged) | `T-01` | Commit `e81be99`: 50.02 MiB FTS5 trigram ratio `2.859x <= 4.0x` (6/6 UTF-8/code/substring queries PASS), 100-op offline/writeback/`ENOSPC` mount harness PASS, 6/6 `CGO_ENABLED=0` cross-builds PASS, `golangci-lint` 0 issues, 23 Go deps BSD/MIT/Apache-2.0, `UNVERIFIED` targets recorded. Reviewer: **PASS**. |
| **T-03** | Backend: Auth, Accounts, Scoped Tokens, TLS & Audit Log | Backend | `done` | `builder-t03` | `feat/t03-auth-tls` (merged) | `T-01` | Commit `03a7109`: `golangci-lint` 0 issues, `go test -v -count=1` 22/22 PASS (incl. 9 adversarial security tests), `CGO_ENABLED=0 go build` PASS, `check-licenses` 26 Go + 229 npm PASS. Reviewer: **PASS**. |
| **T-04** | Backend: Content-Addressed Blobs, Chunked Uploads, File CRUD & S3 Backend | Backend | `done` | `builder-t04` | `feat/t04-blobs-crud` (merged) | `T-03` | Commit `0f6d362`: zero new Go deps (pure-Go stdlib SigV4 S3), `golangci-lint` 0 issues, `go test -v -count=1` 46/46 PASS (incl. 11 adversarial tests), `CGO_ENABLED=0 go build` PASS, `check-licenses` 26 Go + 229 npm PASS. Live Garage/SeaweedFS S3 marked `UNVERIFIED`. Reviewer: **PASS**. |
| **T-05** | Backend: History, Trash, Conflicts, 3-Way Auto-Merge, Search & Events | Backend | `done` | `builder-t05` | `feat/t05-history-merge-search` | `T-04` | Commit `8bb8ca1` + adversarial tests: zero new Go deps, `golangci-lint` 0 issues, `go test -v -count=1` 67/67 PASS (incl. 7 new adversarial suites covering 3-way merge/CRLF/BOM, Conflict Matrix, 28 FTS5 injection payloads, permission-before-LIMIT, GC 24h race, backup corruption + `instance_id` rotation, SSE revocation, admin-only trash delete), `CGO_ENABLED=0 go build` PASS, `check-licenses` PASS. Reviewer: **PASS**. |
| **T-06** | Backend: MCP Server (Streamable HTTP & Stdio Bridge) | Backend | `todo` | — | — | `T-05` | — |
| **T-07** | Backend: Shared Sync Engine & `onno sync` Desktop Daemon | Backend | `todo` | — | — | `T-05` | — |
| **T-08** | Backend: Virtual Drive Mount (`onno mount` / `onno unmount`) | Backend | `todo` | — | — | `T-02`, `T-07` | — |
| **T-09** | Frontend: Toast & Ink Design System, First-Run Setup, Auth & Files Browser | Frontend | `todo` | — | — | `T-03`, `T-04`, `T-05` | — |
| **T-10** | Frontend: File Preview, Text Editor, 409 Diff, History & Trash | Frontend | `todo` | — | — | `T-09` | — |
| **T-11** | Frontend: Devices & Agents, Selective Sync, Ignored View, Tokens & Settings | Frontend | `todo` | — | — | `T-06`, `T-07`, `T-09` | — |
| **T-12** | Packaging, Installers, OS Services, Upgrade/Uninstall & Docker | Packaging | `todo` | — | — | `T-08`, `T-10`, `T-11` | — |
| **T-13** | End-to-End Acceptance, Scale Envelope & Security Hardening Sign-Off | Verification | `todo` | — | — | `T-12` | — |

## Review & Verification Log
- **2026-12-26 — T-01 (`feat/t01-scaffolding`, commit `9d072d5`, merged `af63f6c`)**: Independent reviewer (`0bf96531-39ee-4926-a705-01551b2b0d14`) caught 3 bugs (`GPLv3`/`LGPL-2.1` regex bypass, missing Go module licence scan, missing `$(go env GOEXE)` in CI). Fixed + added regression tests (`scripts/check-licenses.test.mjs`, 7/7 pass). Re-verification verdict: **PASS**.
- **2026-12-26 — T-02 (`feat/t02-mount-experiment`, commit `e81be99`)**: Independent reviewer (`70963e83-3a96-4ee2-9367-272ef154d848`) verified 50.02 MiB FTS5 trigram ratio `2.859x` (`<= 4.0x`), 6/6 queries, 100-op offline/writeback/`ENOSPC` mount harness, 6/6 `CGO_ENABLED=0` cross-builds, 0 lint issues, isolated `experiments/mount-gate/go.mod`, honest `UNVERIFIED` list. Verdict: **PASS**.
- **2026-12-26 — T-03 (`feat/t03-auth-tls`, commit `03a7109`)**: Independent reviewer (`8386a2b7-684f-42a7-8746-c4c31a82ef1f`) initially **FAILED** on 2 security bugs caught by new adversarial tests: (1) scoped bearer tokens could call admin endpoints and mint root tokens (`Role == "admin"` instead of `IsAdminSession()`/`IsSession`), (2) `NormalizePathPrefix` lacked UTF-8 validation + Unicode NFC normalization. Fixed both in `03a7109` with both adversarial test suites kept unmodified (22/22 tests pass, 0 lint issues). Re-verification verdict: **PASS**.
- **2026-12-26 — T-04 (`feat/t04-blobs-crud`, commit `0f6d362`, merged `7bfbfab`)**: Independent reviewer (`2af266ef-a6c6-4532-9b64-02bf43e35a72`) initially **FAILED** on 3 bugs caught by new adversarial tests: (1) `ContentStream.Read` skipped SHA-256 check at `totalSize` before `EOF`, (2) `verifyingReadCloser` skipped SHA-256 check under `io.CopyN`/`http.ServeContent` on uncached S3/local chunks, (3) `InitUpload` `idempotency_key` collided across tokens/paths of the same user. Fixed all 3 in `0f6d362` with both adversarial test suites (`internal/drive/drive_adversarial_test.go`, `internal/httpapi/files_adversarial_test.go`) committed unmodified (46/46 tests pass, 0 lint issues). Re-verification verdict: **PASS**. Live Garage/SeaweedFS S3 marked `UNVERIFIED`.
- **2026-12-26 — T-05 (`feat/t05-history-merge-search`, commit `8bb8ca1`)**: Independent reviewer (`2622bf4d-6669-4f59-8ef2-2d7a7a835bfd`) wrote 7 adversarial suites (`internal/drive/t05_adversarial_test.go`, `internal/httpapi/t05_adversarial_test.go`) covering 3-way merge/Conflict Matrix, 28 FTS5 injection strings, permission-before-`LIMIT`, GC 24h grace race, backup corruption + `instance_id` rotation, SSE scope/revocation, and admin-session-only permanent trash delete. All 67/67 top-level tests passed, `0` lint issues, zero blocking bugs. Verdict: **PASS**.
