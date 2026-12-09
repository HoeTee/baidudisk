package webbase

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	"github.com/jackc/pgx/v5"
)

const adminGateTimeout = 5 * time.Second

type R3Capabilities struct {
	History, Teams, Operations, Changes, Trash    bool
	MessageBus, SharedWorkerBus                   bool
	Search, Photos, Music, WebPreview, PDFPreview bool
	OperationsAdmin                               bool
	Collab, Wopi                                  bool
	RegistrationEnabled                           func(context.Context) (bool, error)
}

func (a *API) SetR3Capabilities(capabilities R3Capabilities) {
	a.capabilities = capabilities
}

type operationReader func(context.Context, operations.ReadQuery) ([]operations.Record, string, error)

func (read operationReader) Read(ctx context.Context, query operations.ReadQuery) ([]operations.Record, string, error) {
	return read(ctx, query)
}

func (a *API) RegisterOperations(mux *http.ServeMux, key [32]byte) error {
	reader := pgoperations.Store{Pool: a.core.Pool}
	return operations.Register(mux, reader, func(r *http.Request) (operations.AdminAccess, error) {
		p, err := a.authenticate(r, false, false)
		if err != nil {
			return operations.AdminAccess{}, adminAccessError(err)
		}
		gate := func(ctx context.Context, tx pgx.Tx) error {
			return adminAccessError(a.core.RequireServerAdmin(ctx, tx, p))
		}
		ctx, cancel := context.WithTimeout(r.Context(), adminGateTimeout)
		defer cancel()
		if err := pgx.BeginFunc(ctx, a.core.Pool, func(tx pgx.Tx) error { return gate(ctx, tx) }); err != nil {
			return operations.AdminAccess{}, err
		}
		return operations.AdminAccess{
			UserID: string(p.UserID),
			Scope:  operations.ServerAdmin,
			Reader: operationReader(func(ctx context.Context, q operations.ReadQuery) ([]operations.Record, string, error) {
				return reader.ReadAuthorized(ctx, q, gate)
			}),
		}, nil
	}, a.origin, key)
}

func adminAccessError(err error) error {
	switch {
	case errors.Is(err, core.ErrSession):
		return operations.ErrUnauthenticated
	case errors.Is(err, core.ErrScope), errors.Is(err, errCSRF), errors.Is(err, identity.ErrPasswordPending):
		return operations.ErrForbidden
	default:
		return err
	}
}

func (a *API) RegisterAdminDashboard(mux *http.ServeMux, lifecycle core.LifecycleStore, websocketCount func() int) {
	mux.HandleFunc("GET /api/admin/dashboard", a.endpoint(http.StatusOK, func(_ http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), adminGateTimeout)
		defer cancel()
		result, err := lifecycle.Dashboard(ctx, p)
		result.ServerVersion = a.version
		result.ActiveWSSessions = websocketCount()
		return result, err
	}))
}
