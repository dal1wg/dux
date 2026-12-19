// Package migrations embeds the paired MySQL and PostgreSQL schema
// migrations into the master and minion binaries.
//
// Every logical version NNNN must exist in both mysql/ and postgres/ with the
// same file name. Checksums are computed over the exact embedded bytes.
package migrations

import "embed"

// FS holds mysql/*.sql and postgres/*.sql.
//
//go:embed mysql/*.sql postgres/*.sql
var FS embed.FS
