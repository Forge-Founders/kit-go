// Package httpjson writes JSON responses and errors with one fixed shape.
package httpjson

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Text has the messages this package writes by itself. To translate them, change
// the fields once, before the server starts.
var Text = struct {
	Malformed     string // the body is not JSON
	TooLarge      string // the body is over the limit
	Invalid       string // the body is JSON with wrong fields
	WrongType     string // one field has the wrong type
	UnknownField  string // one field is not accepted
	RouteNotFound string
	Unexpected    string
}{
	Malformed:     "The request body is not valid JSON.",
	TooLarge:      "The request body is too large.",
	Invalid:       "Some fields are not valid.",
	WrongType:     "The type is not valid.",
	UnknownField:  "This field is not accepted.",
	RouteNotFound: "Route not found.",
	Unexpected:    "Something went wrong on our side.",
}

// Error is a failure the client may see. Message, Code and Extra are sent; Err
// is only for logs and errors.Is.
type Error struct {
	Status  int            // default 500
	Code    string         // UPPER_SNAKE_CASE, default UNEXPECTED_ERROR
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

// FieldError says what is wrong with one input field.
type FieldError struct {
	Field   string `json:"field"` // name in the JSON, such as "address.city"
	Message string `json:"message"`
}

// Invalid is the answer for input that breaks a rule: 422 INVALID_PARAMS with
// the fields in extra.validation_errors.
func Invalid(message string, fields ...FieldError) Error {
	if fields == nil {
		fields = []FieldError{}
	}
	return Error{
		Status: http.StatusUnprocessableEntity, Code: "INVALID_PARAMS", Message: message,
		Extra: map[string]any{"validation_errors": fields},
	}
}

// AsError finds an Error in err. Any other error becomes a generic 500, so its
// text is not sent to the client.
func AsError(err error) Error {
	var known Error
	if !errors.As(err, &known) {
		known = Error{Message: Text.Unexpected, Err: err}
	}
	if known.Status == 0 {
		known.Status = http.StatusInternalServerError
	}
	if known.Code == "" {
		known.Code = "UNEXPECTED_ERROR"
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
		WriteError(w, Error{Code: "ENCODING_FAILED", Message: Text.Unexpected})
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
	WriteError(w, Error{Status: http.StatusNotFound, Code: "ROUTE_NOT_FOUND", Message: Text.RouteNotFound})
}

func send(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
