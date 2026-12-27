// Package onno exposes root embedded assets such as the canonical agent setup prompt.
package onno

import _ "embed"

// PromptMD is the single canonical source of prompt.md served at GET /prompt.md.
//
//go:embed prompt.md
var PromptMD string
