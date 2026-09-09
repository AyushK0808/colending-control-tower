// Package migrations carries the forward-only schema as embedded SQL.
//
// The files are embedded rather than read from disk so that a built binary
// migrates its own schema with no working directory, no packaging step, and no
// possibility of running against SQL that differs from the code shipped
// alongside it.
package migrations

import "embed"

// FS holds every numbered migration. Files are applied in lexical order, which
// is why they are zero-padded.
//
//go:embed *.sql
var FS embed.FS
