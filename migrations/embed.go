// Package migrations embeds the numbered SQL migration files so that
// cmd/migrate works inside the runtime image, which copies only the compiled
// binaries (no source tree, no migrations directory).
package migrations

import "embed"

// FS contains every `NNNN_name.sql` file in the migrations directory in
// lexical filename order. internal/database.RunMigrations discovers and
// applies them; the same value is used by integration tests, so tests always
// exercise exactly the SQL that ships.
//
//go:embed *.sql
var FS embed.FS
