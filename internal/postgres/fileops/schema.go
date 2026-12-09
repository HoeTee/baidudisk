package fileops

import _ "embed"

// Schema is a forward migration from the integrated schema 2 catalog.
//
//go:embed schema.sql
var Schema string
