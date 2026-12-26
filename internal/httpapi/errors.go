package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

// ErrorBody is the inner payload of the Onno JSON error envelope.
type ErrorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// ErrorResponse is the standard Onno HTTP API error envelope.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	writeJSON(w, status, ErrorResponse{
		Error: ErrorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required or invalid credentials", nil)
	case errors.Is(err, auth.ErrUserDisabled):
		writeError(w, http.StatusForbidden, "user_disabled", "user account is disabled", nil)
	case errors.Is(err, auth.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "permission denied", nil)
	case errors.Is(err, auth.ErrInvalidSetupCode):
		writeError(w, http.StatusForbidden, "invalid_setup_code", "invalid or missing one-time setup code", nil)
	case errors.Is(err, auth.ErrSetupNotNeeded):
		writeError(w, http.StatusConflict, "setup_already_completed", "hub setup has already been completed", nil)
	case errors.Is(err, auth.ErrInviteInvalid):
		writeError(w, http.StatusBadRequest, "invite_invalid", "invite is invalid, expired, or already used", nil)
	case errors.Is(err, auth.ErrConnectInvalid):
		writeError(w, http.StatusBadRequest, "connect_code_invalid", "connect code is invalid, expired, or already used", nil)
	case errors.Is(err, auth.ErrInvalidInput), errors.Is(err, auth.ErrInvalidPath), errors.Is(err, auth.ErrPasswordTooShort):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), nil)
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "resource not found", nil)
	case errors.Is(err, store.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "resource already exists", nil)
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
	}
}
