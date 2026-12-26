# AGENTS.md — Onno Agent Rules

## Start Here
1. Always read `state.md` first to see current ticket status, decisions, blockers, and the next action.
2. Read `spec/implementation-plan.md` and every spec file listed under your ticket's **Read first** section before writing code.
3. For any frontend ticket (`T-09`–`T-11`), you **must** follow `spec/06-ui-design.md` and match the approved mockup in `design-inspirations/01-toast-and-ink.html`.
4. Never mix frontend and backend work in a single ticket.
5. Keep modules deep with small, clean interfaces (see `spec/implementation-plan.md` §1).
6. Clean-room licence rule: Apache-2.0 only. Never copy code from BearDrive (AGPL-3.0). Never add GPL/AGPL dependencies (WinFsp FLOSS exception on Windows for `onno mount` is the sole exception).

## Working rules
- **Done means proven.** Show test output, logs or screenshots for each acceptance criterion.
- **Use what you built.** Mount the drive, connect a real MCP client and click through the UI as a user would. If you can't test a platform, mark it `UNVERIFIED`.
- **Don't grade your own work.** A fresh agent reviews and tests every ticket.
- **Stop at one-way doors.** Ask me before deleting user data, running destructive migrations, publishing, merging to main, spending money or adding dependencies.
- **Turn corrections into checks.** Every fixed mistake gets a test or lint rule that fails if it returns.
- **Never weaken a test or target to pass.**
- **Test only on disposable data and folders.**

## Ticket Workflow
1. Claim one `todo` ticket whose blockers are `done`; set its status to `in-progress`, owner, and branch (`feat/tXX-short-name`) in `state.md`.
2. Implement the vertical slice cleanly against the spec; run all linters, unit/integration/E2E tests, and capture proof (command output, logs, or screenshots).
3. Move status to `in-review` in `state.md` and hand off to a **fresh reviewer agent**.
4. Only after the fresh reviewer agent independently runs the checks and signs off in `state.md` may the ticket move to `done` (never merge to `main` without explicit user approval).
