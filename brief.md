Onno

An open-source, self-hosted shared drive for every machine and agent: like OneDrive, but yours. Mount it on your computer or connect a cloud agent over MCP, and everyone works from the same files.

Functionalities
Mount as a drive on Windows, macOS and Linux (onno mount)
Sync selected folders for offline work
Connect agents over MCP, with no mount needed
Any file type and any tool: documents, code, media, datasets
Web app for browsers and phones: browse, preview, edit text, upload, download
History: who or what changed each file, with restore and trash
Conflicts: merge non-overlapping text edits; otherwise keep both copies. Never lose data silently
Access: a separate revocable token per person and agent, limited to chosen folders, read-only or read-write
Search by file name and text content
Scripts: CLI and HTTP API
Usage examples
Handoff: Claude Code writes research.md, Codex reads it and writes draft.md, and I edit the draft from my laptop.
Two machines: I save a file on a Windows PC and it appears on a Linux server.
Cloud agent: a sandbox with a 1-hour token for one folder reads inputs and writes results over MCP.
Offline: two people edit the same file offline. Both versions survive reconnection.
Undo: an agent overwrites a file and I restore the previous version.
Phone: I open a report an agent wrote and fix a line.
Features, UI and UX
First run: install, create an admin account, connect a second device or agent with one copied command
Screens: files, file preview and editor, history, trash, devices and agents, tokens, settings
Every change shows its author (person or agent) and device
Clear states for synced, syncing, offline, conflict, empty, loading and error
Keyboard navigation, readable contrast, light and dark themes, phone-width layout
Plain language. No jargon where a normal word works
Visual style comes from spec/06-ui-design.md
Tech stack (proposed; challenge it in the interview)
Hub and CLI: Go, one binary for each OS, plus a Docker image
Metadata: SQLite
File storage: content-addressed blobs on local disk; S3-compatible storage optional
Mounting: WebDAV first; compare against WinFsp (Windows) and FUSE or NFS (macOS, Linux) with a small experiment
Agents: MCP over Streamable HTTP and stdio
Web: React, TypeScript, Vite
Deploy: own machine, home server or any cloud VM
More context
Free means open-source software, no subscription and no seat fees. Hardware and cloud bills belong to whoever hosts it
"Works everywhere" means: native mount on Windows, macOS and Linux; web app on iOS and Android; MCP or HTTP for cloud agents
Test WebDAV limits early, especially large files and authentication on Windows
BearDrive is a similar AGPL-3.0 project. Study its behaviour; do not copy its code
Licence: Apache-2.0 proposed; confirm with me
Not in version 1: live co-editing, CSV row merging, billing, native mobile apps
