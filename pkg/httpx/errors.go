package httpx

import (
	"errors"
	"net/http"
)

// WriteError writes status with an ErrorBody carrying code and msg.
func WriteError(w http.ResponseWriter, status int, code, msg string) {
	WriteJSON(w, status, ErrorBody{Error: Error{Code: code, Message: msg}})
}

// WriteBodyError writes the response for an error returned by ReadJSON: 413
// body_too_large for ErrBodyTooLarge, 400 invalid_body for ErrInvalidBody,
// and 500 internal for anything else.
func WriteBodyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrBodyTooLarge):
		WriteError(w, http.StatusRequestEntityTooLarge, "body_too_large", err.Error())
	case errors.Is(err, ErrInvalidBody):
		WriteError(w, http.StatusBadRequest, "invalid_body", err.Error())
	default:
		WriteError(w, http.StatusInternalServerError, "internal", "failed to read request body")
	}
}

// AllowMethod wraps h so a request with any method other than method gets
// 405 method_not_allowed, with an Allow header, in the shared error shape
// rather than net/http's plain-text default.
func AllowMethod(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only "+method+" is supported")
			return
		}
		h(w, r)
	}
}
