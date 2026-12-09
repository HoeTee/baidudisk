package library

import _ "embed"

// Schema adds indexed names and private user relations to the R3N catalog.
//
//go:embed schema.sql
var Schema string

// ContentSchema is an optional, separately admitted migration. It installs
// the durable indexing queue and its current-head trigger.
//
//go:embed content.sql
var ContentSchema string
