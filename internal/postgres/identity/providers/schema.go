package providers

import _ "embed"

// SchemaSQL is additive and belongs in the next installation migration.
//
//go:embed schema.sql
var SchemaSQL string
