package wopi

import (
	"context"
	"errors"
	"net/http"

	"github.com/AtalayaLabs/OxiCloud/internal/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

type Lock struct {
	Value, Launch string
	Version       contract.VersionID
	Session       contract.SessionID
}

type Locks interface {
	Get(context.Context, pgx.Tx, string) (Lock, error)
	Set(context.Context, pgx.Tx, string, Lock) error
	Delete(context.Context, pgx.Tx, string) error
}

type Authenticate func(*http.Request, bool) (contract.Principal, error)

type Service struct {
	editor       collab.Editor
	locks        Locks
	discovery    discovery
	callback     string
	authenticate Authenticate
	secret       [32]byte
}

// New validates explicitly configured origins and requires successful discovery.
// secret is the application's stable, WOPI-specific signing key.
func New(ctx context.Context, editor collab.Editor, locks Locks, auth Authenticate, editorOrigin, callbackOrigin string, secret [32]byte) (*Service, error) {
	if editor == nil || locks == nil || auth == nil {
		return nil, errors.New("WOPI requires an editor store, locks and browser authentication")
	}
	if secret == ([32]byte{}) {
		return nil, errors.New("WOPI signing key is unavailable")
	}
	callback, err := localOrigin(callbackOrigin)
	if err != nil {
		return nil, err
	}
	d, err := discover(ctx, editorOrigin)
	if err != nil {
		return nil, err
	}
	return &Service{editor: editor, locks: locks, discovery: d, callback: callback.String(), authenticate: auth, secret: secret}, nil
}
