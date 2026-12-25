package httpjson

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// Read decodes one JSON value from the request body. Bodies over maxBytes,
// unknown fields and data after the value are rejected. The returned error is
// an Error ready for WriteError: 413 PAYLOAD_TOO_LARGE or 400 INVALID_BODY.
// Required fields and business rules are up to the caller.
func Read[T any](w http.ResponseWriter, r *http.Request, maxBytes int64) (T, error) {
	var value T
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&value)
	if err == nil {
		_, err = decoder.Token()
		if errors.Is(err, io.EOF) {
			return value, nil
		}
		if err == nil {
			err = errors.New("data after the JSON value")
		}
	}
	var zero T
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return zero, Error{Status: http.StatusRequestEntityTooLarge, Code: "PAYLOAD_TOO_LARGE", Message: "Request body is too large", Err: err}
	}
	return zero, Error{Status: http.StatusBadRequest, Code: "INVALID_BODY", Message: "Request body is not valid", Err: err}
}
