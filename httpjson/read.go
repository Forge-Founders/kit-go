package httpjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// wholeBody is the field name when the problem is not in one field.
const wholeBody = "request_body"

// Read decodes one JSON value from the request body. The returned error is an
// Error ready for WriteError:
//
//	400 MALFORMED_REQUEST  not JSON, or data after the value
//	413 PAYLOAD_TOO_LARGE  more than maxBytes
//	422 INVALID_PARAMS     unknown field or wrong type, named in validation_errors
//
// Required fields and business rules are up to the caller; see Invalid.
func Read[T any](w http.ResponseWriter, r *http.Request, maxBytes int64) (T, error) {
	var value, zero T
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
	if err != nil {
		return zero, readError(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return zero, readError(err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("data after the JSON value")
		}
		return zero, readError(err)
	}
	return value, nil
}

func readError(err error) Error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return Error{Status: http.StatusRequestEntityTooLarge, Code: "PAYLOAD_TOO_LARGE", Message: Text.TooLarge, Err: err}
	}
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) {
		return invalidField(wrongType.Field, Text.WrongType, err)
	}
	// encoding/json has no error type for this one.
	if quoted, found := strings.CutPrefix(err.Error(), "json: unknown field "); found {
		field, unquoteErr := strconv.Unquote(quoted)
		if unquoteErr != nil {
			field = ""
		}
		return invalidField(field, Text.UnknownField, err)
	}
	return Error{Status: http.StatusBadRequest, Code: "MALFORMED_REQUEST", Message: Text.Malformed, Err: err}
}

func invalidField(field, message string, cause error) Error {
	if field == "" {
		field = wholeBody
	}
	invalid := Invalid(Text.Invalid, FieldError{Field: field, Message: message})
	invalid.Err = cause
	return invalid
}
