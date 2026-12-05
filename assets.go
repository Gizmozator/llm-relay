// Package assets embeds the built web dashboard. The embed path is relative to
// the repo root, which is why this file lives here and cmd/ imports "llm-relay".
package assets

import "embed"

// Web holds web/dist as built by `make web` (see Makefile). The built output
// is committed because no .gitignore rule ignores web/dist (see the note
// there — the `!web/dist/` line is only a guard against a future regression)
// so a fresh clone can `go build` without a node toolchain. `all:` includes any
// dotfile/underscore file the build may emit (see web/.gitignore, which
// documents this pattern as `go:embed all:web/dist`); without it go:embed
// silently skips them.
//
//go:embed all:web/dist
var Web embed.FS
