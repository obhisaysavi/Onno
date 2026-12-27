# 06 — UI & Visual Design Specification: Onno ("Toast & Ink")

## 1. Design Language & Brand Identity

### 1.1 Core Aesthetic: **Toast & Ink**
Onno is an open-source, self-hosted shared drive for human devices and AI agents. Its visual language — **Toast & Ink** — directly extends Onno's hand-drawn **cat-in-toast logo** into a warm, tactile, printshop-and-stationery workspace. It feels like *your own personal workshop drive*, never a rented corporate SaaS portal.

- **Tone**: Warm, grounded, human-made, plain-spoken, legible under pressure.
- **Surface Philosophy**: Unbleached warm paper canvas with a faint dot-grid (`24px` pitch), crisp dark-ink structural borders (`1.5px`), and restrained tactile offset shadows (`2px–3px`, zero blurry SaaS drop-shadows).
- **Plain Language Mandate**: Use everyday words (`Synced`, `2 copies kept`, `Ignored by default`, `Cloud-only`, `Revoke access`) — never raw internal jargon (`blob hash`, `CRDT`, `hydrate`, `409 precondition`).

### 1.2 Signature Visual Elements
If the Onno logo were hidden, the interface remains unmistakably Onno through three signature devices:
1. **Crust-Tab Paper Sheets**: Primary content containers (file browser table, document reader/editor, sync status card) carry a `3.5px` solid terracotta **crust top border** (`--crust-accent`) over a `1.5px` ink frame (`--border-ink`) and hard offset shadow (`--shadow-tactile`).
2. **Human vs. Agent Ink Stamps**: Every revision and file row distinguishes who acted in under a second:
   - **Human Device Stamp**: Solid warm parchment pill (`--human-bg`) with subtle soft border (`Avi · ThinkPad`).
   - **AI Agent Stamp**: **Dashed-border** violet-ink monospace stamp (`1.5px dashed --agent-border`, `JetBrains Mono`), e.g. `Claude Code · MCP`, `Codex · MCP`.
3. **Hand-Inked Cat-in-Toast Micro-Illustrations**: Compact, single-weight SVG line-art states (sleeping cat for offline, two overlapping toast slices for conflict, empty plate for empty folder, magnifying glass cat for no search results) drawn in the exact stroke language of the logo.

### 1.3 Reference Mockup
Approved visual reference: [01-toast-and-ink.html](file:///c:/Users/aviroop/Desktop/onno/design-inspirations/01-toast-and-ink.html).

---

## 2. Design Tokens (Exact Values)

All tokens are exposed as CSS custom properties on `:root` (`data-theme="light"`) and `[data-theme="dark"]`. Components **must** reference semantic tokens only — never hardcoded hex values.

### 2.1 Colour Palettes (WCAG 2.1 AA Verified)
All primary text combinations exceed `7:1` (AAA); secondary/muted text and status badges meet or exceed `4.5:1` for normal text and `3:1` for UI controls/borders.

| Token | Light Theme (`default`) | Dark Theme (`[data-theme="dark"]`) | Usage |
| :--- | :--- | :--- | :--- |
| `--bg-canvas` | `#FAF6EE` | `#161311` | Page backdrop (with `24px` dot grid) |
| `--bg-surface` | `#FFFDF9` | `#201B18` | Cards, sidebar, topbar, paper sheets |
| `--bg-subtle` | `#F2EBD9` | `#2A231F` | Table headers, code blocks, secondary fills |
| `--bg-hover` | `#F5EFE2` | `#2E2722` | Interactive row / button hover |
| `--bg-overlay` | `rgba(31, 26, 23, 0.45)` | `rgba(10, 8, 7, 0.68)` | Modal / drawer scrim |
| `--ink-primary` | `#1F1A17` | `#F4EDE2` | Headings, file names, body copy |
| `--ink-secondary` | `#5A4F47` | `#C5B9AB` | Descriptions, secondary labels |
| `--ink-muted` | `#70645B` | `#9E9184` | Timestamps, metadata, breadcrumbs |
| `--ink-on-accent` | `#FFFDF9` | `#161311` | Text/icons on `--crust-accent` buttons |
| `--border-ink` | `#2A221D` | `#4E423A` | Primary structural borders, focus frames |
| `--border-soft` | `#DCD2C0` | `#362E29` | Row dividers, dot-grid dots, dashed separators |
| `--crust-accent` | `#B84A1E` | `#EC8452` | Primary CTA, active nav bar, crust top rule |
| `--crust-accent-hover` | `#9B3B15` | `#F39B70` | Primary CTA hover |
| `--crust-tint` | `#FBE9DF` | `#3B2419` | Active nav fill, folder icon well |
| `--focus-ring` | `#1F1A17` | `#EC8452` | `2px solid` keyboard focus outline (`2px` offset) |

#### Semantic Actor & State Tokens
| Token | Light Theme | Dark Theme | Usage |
| :--- | :--- | :--- | :--- |
| `--human-bg` | `#F3EAD8` | `#30271E` | Human author pill background |
| `--human-ink` | `#4A3724` | `#EBD8BF` | Human author pill text |
| `--agent-bg` | `#EFE8FC` | `#2B2142` | Agent stamp background |
| `--agent-ink` | `#4A2B8C` | `#D4C2FF` | Agent stamp text |
| `--agent-border` | `#8B6CD9` | `#8E72D6` | Agent stamp dashed border (`1.5px dashed`) |
| `--synced-bg` | `#E1F2E8` | `#173324` | Synced / success badge fill |
| `--synced-ink` | `#1C5E3B` | `#72D8A3` | Synced / success text & dot |
| `--syncing-bg` | `#FDF0D5` | `#3A2A10` | Syncing / warning / progress fill |
| `--syncing-ink` | `#804B04` | `#F2BF66` | Syncing / warning text |
| `--offline-bg` | `#EAE6DF` | `#2C2825` | Offline badge fill |
| `--offline-ink` | `#4D463F` | `#C7BEB6` | Offline badge text |
| `--conflict-bg` | `#FCE6E3` | `#3D1B18` | Conflict row tint, error banner fill |
| `--conflict-ink` | `#9E241B` | `#FF948A` | Conflict / destructive text |
| `--conflict-border` | `#C43B31` | `#E06458` | Conflict / error border (`1.5px`) |
| `--diff-add-bg` | `#DFF4E7` | `#163626` | Diff added line background |
| `--diff-add-ink` | `#155734` | `#83E0B0` | Diff added line text |
| `--diff-del-bg` | `#FCE4E1` | `#3D1B19` | Diff removed line background |
| `--diff-del-ink` | `#962118` | `#FF9B93` | Diff removed line text |

### 2.2 Elevation, Radii & Spacing Tokens
| Token | Value | Notes |
| :--- | :--- | :--- |
| `--shadow-tactile` | Light: `3px 3px 0 #2A221D` / Dark: `3px 3px 0 #0A0807` | Paper sheets, modals, popovers |
| `--shadow-sm` | Light: `2px 2px 0 #2A221D` / Dark: `2px 2px 0 #0A0807` | Active nav item, primary buttons, detail cards |
| `--radius-xs` | `4px` | Kbd hints, checkboxes, segmented buttons |
| `--radius-sm` | `6px` | Inputs, buttons, nav items, code blocks, stamps |
| `--radius-md` | `10px` | Paper sheets, detail cards, banners, modals |
| `--radius-pill` | `999px` | Status chips, count badges, storage bar |
| `--space-1` .. `--space-8` | `4, 8, 12, 16, 20, 24, 28, 36px` | 4px base rhythm |
| `--sidebar-w` | `248px` | Fixed desktop sidebar width |
| `--topbar-h` | `60px` | Sticky desktop header height (`56px` on phone) |
| `--content-max` | `1180px` | Maximum readable workspace width |
| `--touch-min` | `44px` | Minimum interactive hit target on phone |

### 2.3 Theme Selection & Persistence
- Default: follows `prefers-color-scheme`.
- User override in Settings (`Light` / `Dark` / `System`) persists in `localStorage['onno-theme']` and applies via `<html data-theme="...">` before first paint to prevent flash of unstyled theme.

---

## 3. Typography

All fonts are **self-hosted WOFF2** bundled in the Vite build (no external Google Fonts dependency on self-hosted or air-gapped hubs).

| Role | Font Family | Fallback Stack | Licence |
| :--- | :--- | :--- | :--- |
| `--font-display` | **Fraunces** (500, 600, 700, opsz) | `Georgia, 'Times New Roman', serif` | SIL OFL 1.1 |
| `--font-sans` | **Plus Jakarta Sans** (400, 500, 600, 700) | `system-ui, -apple-system, sans-serif` | SIL OFL 1.1 |
| `--font-mono` | **JetBrains Mono** (400, 500, 600) | `ui-monospace, SFMono-Regular, monospace` | SIL OFL 1.1 |

### Type Scale
| Style | Font | Size (Desktop / Phone) | Weight | Line Height | Tracking | Usage |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `display-lg` | `--font-display` | `30px` / `23px` | `600` | `1.15` | `-0.02em` | Page & folder titles, doc `<h1>` |
| `display-md` | `--font-display` | `22px` / `19px` | `600` | `1.2` | `-0.015em` | Section headers, modal titles, doc `<h2>` |
| `heading-sm` | `--font-sans` | `15px` / `15px` | `700` | `1.35` | `-0.01em` | Card titles, alert headlines |
| `body` | `--font-sans` | `14px` / `14px` | `400/500` | `1.55` | `0` | UI copy, file names (`600`), markdown paragraphs (`1.65`) |
| `caption` | `--font-sans` | `12px` / `12px` | `500/600` | `1.4` | `0` | Subtitles, status chips, human pills |
| `mono-ui` | `--font-mono` | `12px` / `11.5px` | `500` | `1.4` | `0` | Breadcrumbs, agent stamps, file sizes, timestamps (`font-variant-numeric: tabular-nums`) |
| `mono-label` | `--font-mono` | `10.5px` / `10.5px` | `500` | `1.2` | `+0.07em` | Uppercase table headers, sidebar section labels |
| `code` | `--font-mono` | `13px` / `12.5px` | `400` | `1.6` | `0` | Text editor, source viewer, CLI snippets |

---

## 4. Layout & Responsive Grid

### 4.1 Breakpoints
- **Desktop (`>= 1024px`)**: `248px` sticky left sidebar + fluid main column (`max-width: 1180px`, `24px 28px` padding). Preview/editor uses a 2-column split (`1fr 296px`) for document + metadata/history drawer.
- **Tablet (`821px – 1023px`)**: `216px` sidebar; preview details drawer stacks below the document or toggles as a slide-over sheet.
- **Phone (`<= 820px`, verified at `390×844`)**:
  - Sidebar hidden; replaced by compact `56px` topbar (logo + wordmark + icon-only `+` button + `Upload` button) and fixed `60px` bottom navigation bar (`Files`, `Search`, `Devices`, `More` drawer for History/Trash/Ignored/Tokens/Settings).
  - Content padding `16px 14px 86px` (clears bottom nav).
  - Tables transform into vertical flex rows inside the paper sheet: Line 1 = icon + filename + subtitle; Line 2 = indented (`44px`) wrapping row of Author Stamp + Status Chip. Size and relative timestamp move to file details/overflow menu.
  - Zero horizontal page overflow (`min-width: 0` on all grid children; horizontal scroll strictly scoped inside `<pre>` and wide diff blocks).

### 4.2 Canvas Decoration
- Subtle dot-grid paper backdrop: `background-image: radial-gradient(var(--border-soft) 0.75px, transparent 0.75px); background-size: 24px 24px;`
- Ignored file rows use a `45deg` subtle diagonal hatch (`repeating-linear-gradient(-45deg, transparent 0 8px, var(--bg-subtle) 8px 10px)`) at `0.72` opacity so ignored paths are visually unmistakable even without colour.

---

## 5. Core Components & Interactive States

Every interactive control must implement all five states: **default**, **hover**, **active/pressed**, **focus-visible** (`2px solid var(--focus-ring); outline-offset: 2px`), and **disabled** (`opacity: 0.45; cursor: not-allowed; box-shadow: none`).

### 5.1 Buttons
- **Primary (`.btn-primary`)**: `--crust-accent` fill, `--ink-on-accent` text, `1.5px solid --border-ink`, `--shadow-sm`. Hover shifts `translate(-1px, -1px)` with `--crust-accent-hover`. Active presses to `translate(1px, 1px); box-shadow: none`.
- **Secondary (`.btn`)**: `--bg-surface` fill, `--ink-primary` text, `1.5px solid --border-ink`. Hover adds `--bg-hover` + `--shadow-sm`.
- **Danger (`.btn-danger`)**: `--conflict-bg` fill, `--conflict-ink` text, `1.5px solid --conflict-border`. Used for permanent delete, token revocation, and unlinking devices.
- **Ghost / Icon (`.btn-ghost`)**: Transparent until hover (`--bg-hover`), minimum `36×36px` desktop / `44×44px` phone.

### 5.2 Inputs, Selects & Toggles
- `1.5px solid --border-ink`, `--bg-canvas` fill, `6px` radius, `8px 12px` padding.
- Focus: `--bg-surface` fill + `2px solid --focus-ring` outline.
- Validation error: `--conflict-border` + plain-language helper text below input with `aria-describedby`.
- Search input displays a monospace `⌘K` / `/` shortcut badge on desktop.

### 5.3 Paper Sheet & Crust-Tab Container
- `--bg-surface`, `1.5px solid --border-ink`, `border-top: 3.5px solid --crust-accent`, `10px` radius, `--shadow-tactile`.
- Used for primary workspace views (file table, document reader/editor, token table, setup card).

### 5.4 Status Chips & Explicit System States (FR-13)
Every required state has a distinct colour, icon, and plain-language label (never colour-only):

| State | Visual Treatment | Icon (Lucide) | Example Copy |
| :--- | :--- | :--- | :--- |
| `synced` | `--synced-bg` / `--synced-ink`, solid `7px` dot | `CheckCircle2` | `Synced` / `Synced locally` |
| `syncing` | `--syncing-bg` / `--syncing-ink`, pulsing dot or progress bar | `RefreshCw` (slow spin) | `Syncing 64%` / `Uploading chunk 3 of 5` |
| `offline` | `--offline-bg` / `--offline-ink`, dashed border | `WifiOff` | `Offline · Changes queued` |
| `conflict` | `--bg-surface` / `--conflict-ink`, `1.5px solid --conflict-border` | `AlertTriangle` | `Conflict` / `2 copies kept` |
| `empty` | Centered cat-in-toast SVG illustration + headline + primary CTA | Custom SVG | `This folder is empty` |
| `loading` | Warm paper shimmer blocks (`--bg-subtle` → `--bg-hover`) matching final row geometry | Skeleton | `aria-busy="true"` |
| `error` | `--conflict-bg` banner, `5px` left `--conflict-border`, retry action | `XCircle` | `Could not reach hub. Retry` |

### 5.5 Actor Attribution Stamps
- **Human**: `<span class="stamp stamp-human">` — solid `--human-bg`, `1px solid --border-soft`, `--font-sans` `600`, format `<Name> · <Device>` (e.g. `Avi · ThinkPad`).
- **Agent**: `<span class="stamp stamp-agent">` — `--agent-bg`, `1.5px dashed --agent-border`, `--font-mono` `500`, format `<Agent> · MCP` (e.g. `Claude Code · MCP`).

### 5.6 Modals, Drawers & Toasts
- **Modals**: Centered `max-width: 520px` crust-tab paper sheet over `--bg-overlay`, focus-trapped, closes on `Esc` or scrim click.
- **Toast Notifications**: Bottom-right stack (top-center on phone), `1.5px solid --border-ink`, `--shadow-sm`, auto-dismiss `5s` for non-destructive info, persistent with `Undo` or `Dismiss` for destructive/conflict events.

---

## 6. Illustrations, Icons & Asset Licences

### 6.1 Brand Mark (Original SVG — Apache-2.0)
The hand-drawn cat-in-toast logo is rendered as an inline SVG using `stroke="currentColor"` with `--bg-canvas` bread fill and `--bg-surface` cat-face fill so it adapts cleanly to Light and Dark themes without raster halos. Minimum display size: `24×24px`.

### 6.2 Custom Hand-Inked Illustrations (Original SVG — Apache-2.0)
All empty/error/onboarding states use `120×100px` single-weight (`2.5px` stroke, `round` caps/joins) SVG illustrations matching the logo's hand-drawn style, coloured exclusively with `--ink-primary`, `--bg-canvas`, and `--crust-accent`:
1. **Empty Folder**: Cat-in-toast peeking over an open paper folder tab.
2. **Conflict State**: Two slightly offset toast slices with a tiny dashed bridge between them.
3. **Offline State**: Sleeping cat-in-toast (`z z`) next to a disconnected plug.
4. **Empty Trash**: Tidy crumb-free plate with two tiny sparkles.
5. **No Search Matches**: Cat-in-toast holding a round magnifying glass.

### 6.3 UI Iconography (Openly Licensed)
- **Library**: **Lucide Icons** (`lucide-react`) — **ISC Licence** (permissive, Apache-2.0 compatible; no GPL/AGPL dependency).
- **Styling Rules**: `size={16}` in nav/table/buttons (`20` in mobile nav), `strokeWidth={1.85}`, `strokeLinecap="round"`, `strokeLinejoin="round"` to harmonize with the hand-drawn logo.
- **Licence Record**: Record `lucide-react` (ISC) and bundled WOFF2 fonts (`Fraunces`, `Plus Jakarta Sans`, `JetBrains Mono` — SIL OFL 1.1) in `THIRD_PARTY_LICENSES.md` and CI licence check.

---

## 7. Motion & Animation Rules

Motion is **sparse, tactile, and mechanical** — inspired by index cards and rubber stamps, never bouncy or floaty.

| Interaction | Animation | Duration / Easing |
| :--- | :--- | :--- |
| Button hover / press | `transform: translate(-1px, -1px)` / `translate(1px, 1px)` | `100ms ease-out` |
| Row / nav hover | Background tint transition only | `100ms ease` |
| Modal / drawer enter | `opacity 0→1` + `translateY(6px→0)` | `160ms cubic-bezier(0.2, 0.8, 0.2, 1)` |
| Syncing indicator | Subtle icon rotation (`360deg` / `1.8s linear`) or progress bar width | `200ms ease-out` |
| Skeleton loading | Gentle opacity pulse (`0.55 ↔ 1.0`) | `1.4s ease-in-out infinite` |

**Reduced Motion (`@media (prefers-reduced-motion: reduce)`)**: Disable all transforms, spins, and pulses; keep instant state transitions only.

---

## 8. Screen-by-Screen Specification (Every Screen in `spec/01-product.md`)

### 8.1 Passwordless Entry, First-Run Checklist & Tabs (`FR-11`, `FR-14`, `FR-15`)
- **Passwordless Entry**: No password form anywhere. Opening the Web UI via `onno open` or a phone QR code lands on `/auth/link?code=...`, which redeems the single-use link into an `HttpOnly` session and redirects into the app. An unauthenticated visitor sees a centered Crust-Tab Paper Sheet explaining how to run `onno open` on the host (or scan a QR code from the host).
- **First-Run Checklist** (driven by real hub state, visible on the Home / Getting Started view and dismissible once complete):
  1. **Connect your agent**: One-click Copy prompt button (`Read http://127.0.0.1:<port>/prompt.md and follow it to connect to Onno.`) + live list of connected agents with revoke controls.
  2. **Add your files**: Drag-and-drop zone supporting both files and folders with resumable chunked progress, paired side-by-side with the equivalent terminal command (`onno put <path> /<name>`).
  3. **Share with another PC**: Direct step into turning on sharing and creating a 24h invite.
- **Additional Workspace Tabs**:
  - **Things to try**: Plain-language starter workflows and copyable agent prompts.
  - **Tools**: Live MCP tool list (including `get_skill`), CLI mirror commands, `prompt.md` copy/inspect, and cloud-synced folder backup instructions (`onno backup`).
- **Sharing & Devices**:
  - Owner sharing toggle (`Off — this PC only`, `Same network`, `Tailscale`, `My own domain`) with plain-language reachability copy and firewall confirmation notice.
  - Pending join approval banner (`PC X wants to join` with **Approve** and **Reject** buttons).
  - "Add a person or PC" modal (name, folders, read or read+write) generating Windows + macOS/Linux commands and a single-use phone QR code (with self-signed TLS browser warning).
  - People & devices list with last seen, inline folder access editing, and one-click immediate revoke.

### 8.2 Files Browser (`FR-1`, `FR-2`, `FR-5`, `FR-6`, `FR-9`, `FR-11`, `FR-12`)
- **Header**: Monospace breadcrumb trail (`Home / research / q4-launch`), Fraunces folder title, selective-sync pill (`Synced locally` or `Cloud-only`), and conflict summary chip when conflicts exist in subtree.
- **Topbar**: Search input (`Search file names and text...` with `⌘K`), `+ New file / folder` menu, `Upload` primary CTA. Drag-and-drop onto the sheet shows a dashed terracotta drop frame (`Drop files to upload to q4-launch`).
- **Chunked Upload Tray**: Floating bottom-right compact paper card showing active resumable uploads (filename, chunk progress bar, speed, pause/resume/cancel). Fails early with an inline error card if hub disk space is below the safety reserve (`FR-6`).
- **File List Columns (Desktop)**: `Name` (icon + filename + 1-line subtitle), `Last changed by` (Human pill or dashed Agent stamp), `Status` (`Synced`, `Syncing 64%`, `Conflict`, `Cloud-only`, `.onnoignore`), `Size` (tabular mono), `Updated` (relative time, exact ISO timestamp on hover).
- **Search Results Mode**: Live dropdown or full-page filtered view separating **Filename matches** and **Text content matches** (with highlighted snippet), strictly scoped to caller's permitted folders.
- **Keyboard Navigation**: `↑`/`↓` move row focus, `Enter` opens folder/file, `Backspace` goes up one folder, `/` or `⌘K` focuses search, `u` opens upload picker.

### 8.3 File Preview & Text Editor (`FR-10`, `FR-11`, `FR-12`)
- **Header**: Breadcrumb + Fraunces filename + action bar (`History (N)`, `Download`, `Edit file` for text/code/Markdown).
- **Conflict Banner (when flagged)**: Full-width `--conflict-bg` alert with `5px` left `--conflict-border`, plain-language explanation (*"Two offline edits overlapped. Both copies were saved safely."*), and `Compare diff` + `Mark resolved` actions.
- **Main Reader/Editor Sheet**:
  - **Segmented Toolbar**: `Rendered` | `Source` | `Diff` (Diff tab visible on conflict or `409 Conflict` stale write). Right side displays `Type · Encoding · Size`.
  - **Markdown**: Sanitized readable prose (`max-width: 65ch`), tables, checkboxes, syntax-styled code blocks.
  - **Code & Plain Text**: `JetBrains Mono` with line numbers, soft-wrap toggle, and inline **Edit mode** (`Save` / `Cancel`, unsaved-changes dot, `⌘S` shortcut).
  - **HTML & SVG (`FR-12`)**: **Never rendered**. Displays a subtle top info strip (`Shown as source text for safety — download to open locally`) above the highlighted source view.
  - **Safe Images / Audio / Video**: Centered media stage on subtle checkerboard/dark-ink frame with native accessible controls.
  - **PDF**: Bundled PDF.js viewer (scripts disabled) with page counter, zoom, and download button.
  - **Office (`.docx`, `.xlsx`, `.pptx`) & Other Binaries**: Centered paper card with file icon, size, hash/revision, plain-language note (`Preview is not available for this file type`), and primary `Download` button.
  - **409 Conflict Save Flow**: Saving a stale edit in the Web Editor opens a side-by-side (stacked on phone) diff view showing *Your edits* vs *Latest saved version* (with author stamp), offering `Keep mine`, `Use latest`, or `Save as separate copy`.
- **Right Details Drawer (Desktop `296px` / Phone stacked below)**:
  - **File details** card (Status, Revision, Size, Retention `90 days`).
  - **Recent history** card (latest 3 revisions with Human/Agent stamps + `View all history` link).

### 8.4 Version History & Restore (`FR-8`, `FR-11`)
- **Layout**: Crust-Tab Paper Sheet timeline of all revisions (retained 90 days by default; current version pinned at top with `Current` badge and `Never auto-pruned` caption).
- **Each Row**: Revision number (`Rev 14`), Human or Agent stamp, relative + absolute timestamp, byte delta (`+420 B`), conflict/auto-merge tag if applicable, and actions: `Preview`, `Compare with current`, `Restore`.
- **Restore Flow**: Clicking `Restore` opens a lightweight confirmation modal (*"Restore Rev 12 as a new revision? Rev 14 will remain in history."*) — never destroys history.

### 8.5 Trash (`FR-8`, `FR-11`)
- **Header**: Page title `Trash` + retention notice (`Deleted files are kept for 90 days before automatic removal`) + `Empty trash` danger button (admin/owner).
- **Table**: Original path, `Deleted by` (Human pill or Agent stamp), `Deleted` timestamp, `Auto-removes in X days`, and actions `Restore` (primary-tinted) and `Delete permanently` (danger modal confirmation).

### 8.6 Ignored Files View (`FR-5`, `FR-11`)
- **Purpose**: Makes `.onnoignore` and default ignore rules transparent so users never wonder why a file did not sync.
- **Top Section**: Active `.onnoignore` rule editor (collapsible code box) + summary of default rules (`.DS_Store`, `Thumbs.db`, `*.tmp`, `~$*`, `.git`, `node_modules`).
- **Ignored Paths Table**: Path, **Reason** pill (`Default rule: node_modules`, `.onnoignore line 4`), and per-folder **Opt-in toggle** for `.git` or `node_modules`.
- **Opt-In Warning Modal**: Toggling `.git` or `node_modules` back in requires confirming an explicit warning card explaining sync volume and no-file-locking caveats (`FR-5`, `FR-7`).

### 8.7 Devices & Agents (`FR-2`, `FR-3`, `FR-11`, `FR-15`)
- **Header**: Title `Devices & Agents` + primary buttons `Connect device` and `Connect MCP agent`.
- **Two Grouped Paper Sheets**:
  1. **Your Devices** (Windows, macOS, Linux): OS icon, device name, mode badge (`Sync folder` / `Mount` / `Both`), live status (`Online · Synced`, `Syncing`, `Offline · Last seen 2h ago`), **Selective Sync Folders** drawer/modal (checkbox tree of folders synced locally on that device; unchecked folders show `Available via mount & web`), and `Disconnect` action.
  2. **Connected Agents**: Dashed-violet agent stamp, transport (`MCP Streamable HTTP` / `MCP stdio`), scoped folder path (`/jobs/run-42`), permission (`Read-write` / `Read-only`), expiry countdown (`Expires in 42m`), and `Revoke` button.
- **`Connect device` Modal (`FR-15`)**: Displays copyable single-use `onno connect` command with a live `10:00` countdown timer and a `Generate new code` button (never exposes raw bearer tokens).
- **`Connect MCP agent` Modal (`FR-15`)**: Folder scope picker, read-only/read-write toggle, expiry selector, then shows ready-to-paste tabs for **Claude Code / stdio** and **Streamable HTTP** JSON snippets with a one-time token reveal banner.

### 8.8 Access Tokens (`FR-11`, `FR-15`)
- **Header**: Title `Access Tokens` + `Create token` primary CTA.
- **Table**: Label, Owner (`Person` or `Agent` stamp), **Folder Scope** (monospace path, e.g. `/jobs/run-42` or `/` All folders), **Access** (`Read-only` / `Read-write`), **Last used**, **Expires**, and `Revoke` danger button.
- **One-Time Reveal Banner**: Immediately after creation, a `--syncing-bg` warning sheet shows the token once with a `Copy` button and plain-language warning (*"Copy this token now. You won't be able to view it again."*).

### 8.9 Settings (`FR-6`, `FR-8`, `FR-11`, `FR-14`)
- **Layout**: Left vertical sub-tabs (or stacked sections on phone) inside Crust-Tab Paper Sheets:
  1. **Appearance & Account**: Theme selector (`Light` / `Dark` / `System`), display name, change password.
  2. **Hub Storage & Limits** *(Admin)*: Disk usage bar, **Safety reserve** threshold warning indicator, optional max file-size cap, version & trash retention days (default `90`).
  3. **Members & Invites** *(Admin)*: Member list + `Create invite link` (single-use copyable URL, no email server required).
  4. **About & Limitations**: Hub version, Apache-2.0 licence link, and honest plain-language note on eventual file-level sync (no POSIX locking / live DB hosting per `FR-7`).

---

## 9. Things to Avoid (Anti-Patterns)

1. **No generic AI-SaaS aesthetics**: Never use purple-to-blue gradients, neon glow shadows, glassmorphism blur cards, or cold grey-on-white Tailwind defaults.
2. **No blurry drop shadows**: Always use crisp hard offset shadows (`--shadow-tactile`, `--shadow-sm`) or flat borders.
3. **No colour-only status indicators**: Every `synced`, `syncing`, `offline`, `conflict`, and `ignored` state must pair colour with text and/or an icon or border style (dashed vs solid).
4. **No rendered HTML or SVG previews**: Never inject user HTML/SVG into the DOM or an iframe; always render as escaped source text (`FR-12`).
5. **No hidden ignore or conflict behaviour**: Never silently hide `.onnoignore` paths or auto-discard overlapping edits without visible flags and recovery actions.
6. **No external CDN runtime dependencies**: Never load fonts, icons, or PDF.js from third-party CDNs at runtime; bundle all assets locally for self-hosted and offline LAN reliability.
7. **No GPL/AGPL UI assets or dependencies**: Only Apache-2.0, MIT, ISC, BSD, or SIL OFL assets may enter the web bundle.
8. **No fake features or out-of-scope UI stubs**: Never add UI placeholders for live co-editing cursors, billing/plans, public share links, comments, or SSO (`spec/01-product.md` Section 4).
