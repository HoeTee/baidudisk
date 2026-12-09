package identity

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/upload"
)

// RegisterLifecycle mounts the account lifecycle alongside Register. The public
// registration origin check should use the same policy as setup and login.
func RegisterLifecycle(mux *http.ServeMux, backend LifecycleBackend, authenticate Authenticate, sameOrigin func(*http.Request) bool) {
	mount := func(pattern string, status int, run action) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			p, err := authenticate(r, true)
			if err != nil {
				lifecycleAuthFailure(w, r, p, err)
				return
			}
			output, err := run(w, r, p)
			lifecycleResponse(w, r, status, output, err)
		})
	}
	mux.HandleFunc("POST /api/auth/register", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !sameOrigin(r) {
			lifecycleAuthFailure(w, r, contract.Principal{}, ErrDenied)
			return
		}
		var input RegistrationInput
		if err := decode(w, r, &input, 16<<10); err != nil {
			lifecycleResponse(w, r, 0, nil, err)
			return
		}
		user, err := backend.RegisterLocal(r.Context(), input)
		lifecycleResponse(w, r, http.StatusCreated, user, err)
	})
	mount("POST /api/admin/users", http.StatusCreated, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
		var input CreateAccountInput
		if err := decode(w, r, &input, 16<<10); err != nil {
			return nil, err
		}
		return backend.Create(r.Context(), p, input)
	})
	for _, route := range []struct {
		pattern string
		action  LifecycleAction
	}{
		{"PUT /api/admin/users/{id}/active", SetAccountActive},
		{"PUT /api/admin/users/{id}/role", SetAccountRole},
		{"PUT /api/admin/users/{id}/password", ResetAccount},
		{"POST /api/admin/users/{id}/promote-to-internal", PromoteAccount},
		{"POST /api/admin/transfer-ownership", TransferOwnership},
		{"DELETE /api/admin/users/{id}", DeleteAccount},
		{"POST /api/auth/upgrade-to-internal", UpgradeAccount},
		{"PUT /api/admin/settings/registration", SetRegistration},
	} {
		mount(route.pattern, http.StatusOK, func(w http.ResponseWriter, r *http.Request, p contract.Principal) (any, error) {
			cmd, err := decodeLifecycleCommand(w, r, route.action)
			if err != nil {
				return nil, err
			}
			output, err := backend.ChangeAccount(r.Context(), p, cmd)
			if err != nil {
				return nil, err
			}
			return lifecycleResult(cmd, output), nil
		})
	}
}

func decodeLifecycleCommand(w http.ResponseWriter, r *http.Request, op LifecycleAction) (cmd LifecycleCommand, err error) {
	cmd.Action = op
	target := r.PathValue("id")
	if target != "" && !upload.IsUUID(strings.ToLower(target)) {
		return cmd, ErrInvalid
	}
	switch op {
	case SetAccountActive:
		var input struct {
			Active *bool `json:"active"`
		}
		if err := decode(w, r, &input, 16<<10); err != nil || input.Active == nil {
			return cmd, ErrInvalid
		}
		cmd.Enabled = *input.Active
	case SetAccountRole:
		var input struct {
			Role AccountRole `json:"role"`
		}
		if err := decode(w, r, &input, 16<<10); err != nil || input.Role.Rank() == 0 {
			return cmd, ErrInvalid
		}
		cmd.Role = input.Role
	case ResetAccount:
		var input struct {
			Password string `json:"new_password"`
		}
		err = decode(w, r, &input, 16<<10)
		cmd.Password = input.Password
	case UpgradeAccount:
		var input struct {
			Password string `json:"password"`
		}
		err = decode(w, r, &input, 16<<10)
		cmd.Password = input.Password
	case TransferOwnership:
		var input struct {
			NewOwner string `json:"new_owner_id"`
		}
		if err := decode(w, r, &input, 16<<10); err != nil || !upload.IsUUID(strings.ToLower(input.NewOwner)) {
			return cmd, ErrInvalid
		}
		target = input.NewOwner
	case SetRegistration:
		var input struct {
			Enabled *bool `json:"registration_enabled"`
		}
		if err := decode(w, r, &input, 16<<10); err != nil || input.Enabled == nil {
			return cmd, &LifecycleError{Status: 400, Key: "InvalidInput", Message: "Missing boolean field 'registration_enabled'"}
		}
		cmd.Enabled = *input.Enabled
	}
	cmd.Target = contract.UserID(strings.ToLower(target))
	return
}

func lifecycleResult(cmd LifecycleCommand, output any) any {
	switch cmd.Action {
	case SetAccountActive:
		if cmd.Enabled {
			return map[string]string{"message": "User activated"}
		}
		return map[string]string{"message": "User deactivated"}
	case SetAccountRole:
		return map[string]string{"message": "User role updated to '" + string(cmd.Role) + "'"}
	case ResetAccount:
		return map[string]string{"message": "Password reset successfully"}
	case TransferOwnership:
		return map[string]any{"message": "Ownership transferred", "new_owner_id": cmd.Target}
	case SetRegistration:
		message := "Public registration disabled"
		if cmd.Enabled {
			message = "Public registration enabled"
		}
		return map[string]any{"message": message, "registration_enabled": cmd.Enabled}
	default:
		return output
	}
}

func lifecycleAuthFailure(w http.ResponseWriter, r *http.Request, p contract.Principal, err error) {
	slog.Info("account lifecycle authentication rejected", "target", "audit", "event", "identity.access_rejected",
		"reason", "request_authentication", "caller_id", p.UserID, "session_id", p.SessionID, "route", r.Pattern)
	if errors.Is(err, upload.ErrPasswordPending) {
		err = ErrPasswordPending
	}
	fail(w, r, err)
}

func lifecycleResponse(w http.ResponseWriter, r *http.Request, status int, value any, err error) {
	var refusal *LifecycleError
	switch {
	case err == nil:
		respond(w, status, value)
	case errors.As(err, &refusal):
		respond(w, refusal.Status, map[string]string{"error_type": refusal.Key, "message": refusal.Message})
	default:
		fail(w, r, err)
	}
}
