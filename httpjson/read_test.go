package httpjson

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	for name, test := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"valid":               {`{"name":"ana"}`, 0, ""},
		"space after":         {"{\"name\":\"ana\"}\n ", 0, ""},
		"exact limit":         {`{"name":"ana"}` + strings.Repeat(" ", 50), 0, ""},
		"empty":               {``, 400, "INVALID_BODY"},
		"unknown field":       {`{"name":"ana","admin":true}`, 400, "INVALID_BODY"},
		"wrong type":          {`{"name":1}`, 400, "INVALID_BODY"},
		"second value":        {`{"name":"ana"}{"name":"bia"}`, 400, "INVALID_BODY"},
		"garbage after":       {`{"name":"ana"}]`, 400, "INVALID_BODY"},
		"large value":         {`{"name":"` + strings.Repeat("a", 100) + `"}`, 413, "PAYLOAD_TOO_LARGE"},
		"large after a value": {`{"name":"ana"}` + strings.Repeat(" ", 100), 413, "PAYLOAD_TOO_LARGE"},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(test.body))
			got, err := Read[input](httptest.NewRecorder(), request, 64)
			if test.code == "" {
				if err != nil || got.Name != "ana" {
					t.Fatalf("Read = %+v, %v", got, err)
				}
				return
			}
			var known Error
			if !errors.As(err, &known) || known.Status != test.status || known.Code != test.code || known.Err == nil {
				t.Fatalf("error = %#v", err)
			}
			if got != (input{}) {
				t.Fatalf("a rejected body returned %+v", got)
			}
		})
	}
}
