# Onno — Project State Ledger

> **First file every new agent must read.** Update this file whenever you claim a ticket, record a decision, hit a blocker, or finish verification. Follow all rules in [AGENTS.md](AGENTS.md).

## Current Status
- **Phase**: `T-01` verified and signed off by independent reviewer (`PASS`). Ready for parallel `T-02` (Mount/FTS5 risk gate) and `T-03` (Backend Auth/Tokens/TLS).
- **Next Action**: Obtain user approval for one-way doors (optional merge of `feat/t01-scaffolding` -> `main` and adding `T-02`/`T-03` Go dependencies), then run `T-02` and `T-03` in parallel git worktrees.
- **Active Blockers**: Awaiting user approval on `T-02`/`T-03` Go dependencies (per `AGENTS.md`).
- **Unverified Platforms/Targets**:
  - Local Windows `go test -race` (`UNVERIFIED` locally: no `gcc` on host; enabled in `.github/workflows/ci.yml` matrix).

## Approved Decisions
| Date | Decision | Reference |
| :--- | :--- | :--- |
| 2026-12-26 | Licence is Apache-2.0; clean-room from BearDrive (AGPL-3.0); WinFsp FLOSS exception only for Windows `onno mount`. | `spec/01-product.md` |
| 2026-12-26 | UI Design Direction selected: **Direction 1 — Toast & Ink** (warm editorial tactile paper, crust-tab sheets, dashed MCP agent stamps, hand-drawn cat-in-toast logo). | `spec/06-ui-design.md`, `design-inspirations/01-toast-and-ink.html` |
| 2026-12-26 | Pre-build mount + FTS5 trigram experiment (`T-02`) runs immediately after scaffolding (`T-01`) and gates `T-08`. | `spec/implementation-plan.md` |
| 2026-12-26 | User approved git init, local Go + `golangci-lint` install, and `T-01` MIT/ISC/Apache-2.0 npm scaffolding deps. | Chat approval |

## Ticket Ledger
Status values: `todo` | `in-progress` | `in-review` | `done` | `blocked`

| Ticket | Title | Type | Status | Owner | Branch | Blockers | Proof of Completion |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **T-01** | Repo Scaffolding, Linting, Test Harness & CI | Scaffolding | `done` | `builder-t01` | `feat/t01-scaffolding` | None | Commit `9d072d5`: `CGO_ENABLED=0 go build` (`onno 0.1.0-dev`), `golangci-lint` 0 issues, `go test` PASS (local `-race` UNVERIFIED: no gcc), `web` lint/tsc/build PASS, `check-licenses` 7/7 adversarial tests PASS. Independent reviewer verdict: **PASS**. |
| **T-02** | Pre-Build Risk Experiment: Cross-OS Mount, FTS5 Trigram & Unsigned Binary Audit | Spike / Gate | `todo` | — | — | `T-01` | — |
| **T-03** | Backend: Auth, Accounts, Scoped Tokens, TLS & Audit Log | Backend | `todo` | — | — | `T-01` | — |
| **T-04** | Backend: Content-Addressed Blobs, Chunked Uploads, File CRUD & S3 Backend | Backend | `todo` | — | — | `T-03` | — |
| **T-05** | Backend: History, Trash, Conflicts, 3-Way Auto-Merge, Search & Events | Backend | `todo` | — | — | `T-04` | — |
| **T-06** | Backend: MCP Server (Streamable HTTP & Stdio Bridge) | Backend | `todo` | — | — | `T-05` | — |
| **T-07** | Backend: Shared Sync Engine & `onno sync` Desktop Daemon | Backend | `todo` | — | — | `T-05` | — |
| **T-08** | Backend: Virtual Drive Mount (`onno mount` / `onno unmount`) | Backend | `todo` | — | — | `T-02`, `T-07` | — |
| **T-09** | Frontend: Toast & Ink Design System, First-Run Setup, Auth & Files Browser | Frontend | `todo` | — | — | `T-03`, `T-04`, `T-05` | — |
| **T-10** | Frontend: File Preview, Text Editor, 409 Diff, History & Trash | Frontend | `todo` | — | — | `T-09` | — |
| **T-11** | Frontend: Devices & Agents, Selective Sync, Ignored View, Tokens & Settings | Frontend | `todo` | — | — | `T-06`, `T-07`, `T-09` | — |
| **T-12** | Packaging, Installers, OS Services, Upgrade/Uninstall & Docker | Packaging | `todo` | — | — | `T-08`, `T-10`, `T-11` | — |
| **T-13** | End-to-End Acceptance, Scale Envelope & Security Hardening Sign-Off | Verification | `todo` | — | — | `T-12` | — |

## Review & Verification Log
- **2026-12-26 — T-01 (`feat/t01-scaffolding`, commit `9d072d5`)**: Independent reviewer (`0bf96531-39ee-4926-a705-01551b2b0d14`) initially **FAILED** on 3 bugs: (1) `GPLv3`/`LGPL-2.1` regex bypass in `scripts/check-licenses.mjs`, (2) missing Go module licence inspection, (3) missing `$(go env GOEXE)` on Windows CI build. All 3 fixed + turned into permanent regression tests (`scripts/check-licenses.test.mjs`, 7/7 pass). Re-verification verdict: **PASS**. Local Windows `go test -race` marked `UNVERIFIED` (no `gcc` on host).
