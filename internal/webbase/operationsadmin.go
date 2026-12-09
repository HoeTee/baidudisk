package webbase

import (
	"context"
	"errors"
	"net/http"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	admin "github.com/AtalayaLabs/OxiCloud/internal/operationsadmin"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/jackc/pgx/v5"
)

// OperationsAdminAccess binds the stock browser session and signed same-origin
// CSRF checks to the live server administrator role and current admin scope.
func (a *API) OperationsAdminAccess(r *http.Request, write bool) (admin.Access, error) {
	p, err := a.authenticate(r, write, false)
	access := admin.Access{Principal: p}
	if err != nil {
		return access, operationsAdminError(err)
	}
	access.Gate = func(ctx context.Context, tx pgx.Tx) error {
		return operationsAdminError(a.core.RequireOperationsAdmin(ctx, tx, p, write))
	}
	err = pgx.BeginFunc(r.Context(), a.core.Pool, func(tx pgx.Tx) error { return access.Gate(r.Context(), tx) })
	return access, err
}

func operationsAdminError(err error) error {
	switch {
	case errors.Is(err, core.ErrSession):
		return admin.ErrUnauthenticated
	case errors.Is(err, core.ErrScope), errors.Is(err, core.ErrDenied), errors.Is(err, errCSRF), errors.Is(err, identity.ErrPasswordPending):
		return admin.ErrForbidden
	default:
		return err
	}
}

// OperationsStatus is the authenticated server-status projection consumed
// during stock AppShell boot and by banner version refreshes.
func (a *API) OperationsStatus(settings admin.Settings) http.HandlerFunc {
	return a.endpoint(http.StatusOK, func(w http.ResponseWriter, r *http.Request, principal contract.Principal) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), adminGateTimeout)
		defer cancel()
		if err := a.core.CheckBrowserAccess(ctx, principal); err != nil {
			return nil, err
		}
		status, err := admin.BannerStatus(ctx, settings)
		if err != nil {
			return nil, err
		}
		status.SetHeader(w)
		return status, nil
	})
}
