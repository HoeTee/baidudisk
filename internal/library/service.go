// Package library implements browser search and per-user resource lists.
package library

import (
	"context"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

type Collection string

const (
	Favorites Collection = "favorites"
	Recent    Collection = "recent"
)

type Target struct {
	ID   string `json:"item_id"`
	Kind string `json:"item_type"`
}

func (t Target) Valid() bool {
	return upload.IsUUID(t.ID) && (t.Kind == "file" || t.Kind == "folder")
}

type PageQuery struct {
	Order, Cursor string
	Kinds         []string
	Limit         int
	Reverse       bool
}

type SearchQuery struct {
	PageQuery
	Text, Folder, Category                                     string
	Recursive, Suggest, Content                                bool
	MinSize, MaxSize                                           *int64
	CreatedAfter, CreatedBefore, ModifiedAfter, ModifiedBefore *int64
}

type Backend interface {
	SearchLibrary(context.Context, contract.Principal, SearchQuery) (any, error)
	ListLibrary(context.Context, contract.Principal, Collection, PageQuery) (any, error)
	SaveLibrary(context.Context, contract.Principal, Collection, Target) error
	BatchFavorites(context.Context, contract.Principal, []Target) (any, error)
	RemoveLibrary(context.Context, contract.Principal, Collection, Target) error
	ClearRecent(context.Context, contract.Principal) error
	ClearSearchCache(context.Context, contract.Principal) error
}
