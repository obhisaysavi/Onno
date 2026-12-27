# Third-Party Licences

Onno is licensed under **Apache-2.0**. All runtime and build dependencies must be Apache-2.0 compatible (MIT, ISC, BSD, Apache-2.0, MPL-2.0 where permitted, SIL OFL 1.1 for fonts). Zero GPL/AGPL dependencies are permitted, with the sole documented exception of **WinFsp** on Windows used under its FLOSS exception for `onno mount`.

## Backend Dependencies (`go.mod`)
- `modernc.org/sqlite` (and transitive `modernc.org/*`, `github.com/ncruces/go-strftime`, `github.com/dustin/go-humanize`, `github.com/mattn/go-isatty`, `github.com/remyoudompheng/bigfft`) — BSD-3-Clause / MIT
- `golang.org/x/crypto`, `golang.org/x/text` (and `golang.org/x/sys`, `golang.org/x/exp`) — BSD-3-Clause
- `github.com/google/uuid` — BSD-3-Clause
- `github.com/fsnotify/fsnotify` — BSD-3-Clause
- `github.com/winfsp/cgofuse` — MIT (Windows WinFsp runtime used under WinFsp FLOSS exception)
- `github.com/hanwen/go-fuse/v2` — BSD-3-Clause (Linux FUSE3 `/dev/fuse`, `CGO_ENABLED=0`)
- `github.com/willscott/go-nfs` (and `github.com/go-git/go-billy/v5`, `github.com/rasky/go-xdr`) — Apache-2.0 / MIT (macOS loopback NFSv3, `CGO_ENABLED=0`)

## Frontend Dependencies (`web/package.json`)
- `react` — MIT
- `react-dom` — MIT
- `lucide-react` — ISC
- `pdfjs-dist` — Apache-2.0
- `vite`, `@vitejs/plugin-react` — MIT
- `typescript` — Apache-2.0
- `eslint`, `@eslint/js`, `typescript-eslint`, `eslint-plugin-react-hooks` — MIT
- `@playwright/test` — Apache-2.0
- `@axe-core/playwright` — MPL-2.0 (dev/test only)

## Brand Assets & Typography
- Onno Cat-in-Toast SVG logo & custom empty-state SVGs — Original Onno artwork (Apache-2.0)
- `Fraunces`, `Plus Jakarta Sans`, `JetBrains Mono` (self-hosted in `web/public/fonts/*.woff2`) — SIL OFL 1.1
