// Package web embeds the compiled React/TypeScript/Vite frontend assets.
package web

import "embed"

// DistFS contains the compiled Vite frontend bundle under dist/.
//
//go:embed all:dist
var DistFS embed.FS
