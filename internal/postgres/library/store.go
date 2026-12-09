package library

import (
	"github.com/AtalayaLabs/OxiCloud/internal/library"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
)

type Store struct{ core.Store }

var _ library.Backend = Store{}
