// Package httpjson writes JSON responses and errors with one fixed shape.
package httpjson

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Error is a failure the client may see. Message, Code and Extra are sent; Err
// is only for logs and errors.Is.
type Error struct {
	Status  int            // default 500
	Code    string         // UPPER_SNAKE_CASE, default INTERNAL_ERROR
	Message string         // default is the status text
	Extra   map[string]any // optional details
	Err     error
}

func (e Error) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Message
}

func (e Error) Unwrap() error { return e.Err }

// AsError finds an Error in err. Any other error becomes a generic 500, so its
// text is not sent to the client.
func AsError(err error) Error {
	var known Error
	if !errors.As(err, &known) {
		known = Error{Message: "internal server error", Err: err}
	}
	if known.Status == 0 {
		known.Status = http.StatusInternalServerError
	}
	if known.Code == "" {
		known.Code = "INTERNAL_ERROR"
	}
	if known.Message == "" {
		known.Message = http.StatusText(known.Status)
	}
	return known
}

// Write sends payload as JSON. When it cannot be encoded, the client gets a 500
// and the cause is returned.
func Write(w http.ResponseWriter, status int, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		WriteError(w, Error{Code: "ENCODING_FAILED", Message: "failed to encode response"})
		return err
	}
	send(w, status, body)
	return nil
}

// WriteError sends {"message", "error_code", "extra"}. It does not log: use
// AsError to decide what to record.
func WriteError(w http.ResponseWriter, err error) {
	known := AsError(err)
	body := struct {
		Message string         `json:"message"`
		Code    string         `json:"error_code"`
		Extra   map[string]any `json:"extra,omitempty"`
	}{known.Message, known.Code, known.Extra}
	raw, encodeErr := json.Marshal(body)
	if encodeErr != nil {
		// Only Extra can fail to encode; the client still needs the error.
		body.Extra = nil
		raw, _ = json.Marshal(body)
	}
	send(w, known.Status, raw)
}

// NotFound answers unknown routes.
func NotFound(w http.ResponseWriter, _ *http.Request) {
	WriteError(w, Error{Status: http.StatusNotFound, Code: "ROUTE_NOT_FOUND", Message: "Route not found"})
}

func send(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
