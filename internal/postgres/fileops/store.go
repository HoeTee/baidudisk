package fileops

import (
	"github.com/AtalayaLabs/OxiCloud/internal/fileops"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
)

// Store uses the shared catalog transaction and authorization primitives.
// Register it only after Schema has been applied and verified.
type Store struct{ core.Store }

var _ fileops.Backend = Store{}
