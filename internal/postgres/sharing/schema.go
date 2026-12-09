package sharing

import _ "embed"

// Schema is an append-only lane migration. Register after catalog and operation
// migrations, together with the public browser capability.
//
//go:embed 001_public_links.sql
var Schema string
