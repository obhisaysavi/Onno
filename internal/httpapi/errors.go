package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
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
	var conflictErr *drive.ConflictError
	if errors.As(err, &conflictErr) {
		details := map[string]any{
			"current_revision": conflictErr.CurrentRevision,
		}
		if conflictErr.CurrentSHA256 != "" {
			details["current_sha256"] = conflictErr.CurrentSHA256
		}
		if conflictErr.Author != "" {
			details["author"] = conflictErr.Author
		}
		if conflictErr.UpdatedAt != nil {
			details["updated_at"] = conflictErr.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")
		}
		if conflictErr.Diff != "" {
			details["diff"] = conflictErr.Diff
			details["diff_truncated"] = conflictErr.DiffTruncated
		}
		writeError(w, http.StatusConflict, "conflict", conflictErr.Error(), details)
		return
	}

	switch {
	case errors.Is(err, auth.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required or invalid credentials", nil)
	case errors.Is(err, auth.ErrUserDisabled):
		writeError(w, http.StatusForbidden, "user_disabled", "user account is disabled", nil)
	case errors.Is(err, auth.ErrForbidden), errors.Is(err, drive.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden", "permission denied", nil)
	case errors.Is(err, auth.ErrInvalidSetupCode):
		writeError(w, http.StatusForbidden, "invalid_setup_code", "invalid or missing one-time setup code", nil)
	case errors.Is(err, auth.ErrSetupNotNeeded):
		writeError(w, http.StatusConflict, "setup_already_completed", "hub setup has already been completed", nil)
	case errors.Is(err, auth.ErrInviteInvalid):
		writeError(w, http.StatusBadRequest, "invite_invalid", "invite is invalid, expired, or already used", nil)
	case errors.Is(err, auth.ErrConnectInvalid):
		writeError(w, http.StatusBadRequest, "connect_code_invalid", "connect code is invalid, expired, or already used", nil)
	case errors.Is(err, auth.ErrLoginLinkInvalid):
		writeError(w, http.StatusUnauthorized, "login_link_invalid", "login link is invalid, expired, or already used", nil)
	case errors.Is(err, auth.ErrJoinInviteInvalid):
		writeError(w, http.StatusBadRequest, "join_invite_invalid", "invite code is invalid, expired, or already used", nil)
	case errors.Is(err, auth.ErrJoinInviteRejected):
		writeError(w, http.StatusForbidden, "join_invite_rejected", "join request was rejected by the host", nil)
	case errors.Is(err, blobs.ErrInsufficientStorage), errors.Is(err, drive.ErrInsufficientStorage):
		writeError(w, http.StatusInsufficientStorage, "insufficient_storage", err.Error(), nil)
	case errors.Is(err, drive.ErrFileTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", err.Error(), nil)
	case errors.Is(err, auth.ErrInvalidInput), errors.Is(err, auth.ErrInvalidPath), errors.Is(err, auth.ErrPasswordTooShort),
		errors.Is(err, drive.ErrInvalidPath), errors.Is(err, drive.ErrInvalidRequest),
		errors.Is(err, drive.ErrChunkMismatch), errors.Is(err, drive.ErrMissingChunks), errors.Is(err, drive.ErrUploadExpired),
		errors.Is(err, blobs.ErrChecksumMismatch), errors.Is(err, blobs.ErrChunkTooLarge), errors.Is(err, blobs.ErrInvalidHash):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), nil)
	case errors.Is(err, store.ErrResyncRequired), errors.Is(err, drive.ErrResyncRequired):
		writeError(w, http.StatusGone, "resync_required", "client cursor expired or hub instance_id changed; full resync required", nil)
	case errors.Is(err, store.ErrNotFound), errors.Is(err, drive.ErrNotFound), errors.Is(err, blobs.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "resource not found", nil)
	case errors.Is(err, store.ErrConflict), errors.Is(err, drive.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "resource already exists", nil)
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error", nil)
	}
}
