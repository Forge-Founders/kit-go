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
		Name    string `json:"name"`
		Address struct {
			Number int `json:"number"`
		} `json:"address"`
	}
	malformed := `{"message":"The request body is not valid JSON.","error_code":"MALFORMED_REQUEST"}`
	tooLarge := `{"message":"The request body is too large.","error_code":"PAYLOAD_TOO_LARGE"}`
	invalid := func(field, message string) string {
		return `{"message":"Some fields are not valid.","error_code":"INVALID_PARAMS","extra":{"validation_errors":[{"field":"` +
			field + `","message":"` + message + `"}]}}`
	}
	for name, test := range map[string]struct {
		body   string
		status int
		want   string
	}{
		"valid":               {`{"name":"ana"}`, 200, ""},
		"space after":         {"{\"name\":\"ana\"}\n ", 200, ""},
		"exact limit":         {`{"name":"ana"}` + strings.Repeat(" ", 50), 200, ""},
		"empty":               {``, 400, malformed},
		"cut":                 {`{"name":"a`, 400, malformed},
		"second value":        {`{"name":"ana"}{"name":"bia"}`, 400, malformed},
		"garbage after":       {`{"name":"ana"}]`, 400, malformed},
		"large value":         {`{"name":"` + strings.Repeat("a", 100) + `"}`, 413, tooLarge},
		"large after a value": {`{"name":"ana"}` + strings.Repeat(" ", 100), 413, tooLarge},
		"unknown field":       {`{"name":"ana","admin":true}`, 422, invalid("admin", "This field is not accepted.")},
		"wrong type":          {`{"name":1}`, 422, invalid("name", "The type is not valid.")},
		"nested wrong type":   {`{"address":{"number":"x"}}`, 422, invalid("address.number", "The type is not valid.")},
		"wrong body type":     {`[]`, 422, invalid("request_body", "The type is not valid.")},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			got, err := Read[input](recorder, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(test.body)), 64)
			if test.want == "" {
				if err != nil || got.Name != "ana" {
					t.Fatalf("Read = %+v, %v", got, err)
				}
				return
			}
			if got != (input{}) || errors.Unwrap(err) == nil {
				t.Fatalf("value = %+v, cause = %v", got, errors.Unwrap(err))
			}
			WriteError(recorder, err)
			if recorder.Code != test.status || recorder.Body.String() != test.want {
				t.Fatalf("%d %s", recorder.Code, recorder.Body)
			}
		})
	}
}

func TestInvalidAlwaysHasTheList(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteError(recorder, Invalid("Revise os dados."))
	if want := `{"message":"Revise os dados.","error_code":"INVALID_PARAMS","extra":{"validation_errors":[]}}`; recorder.Code != 422 || recorder.Body.String() != want {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
}

func TestTextCanBeTranslated(t *testing.T) {
	original := Text
	defer func() { Text = original }()
	Text.RouteNotFound = "Rota não encontrada."
	recorder := httptest.NewRecorder()
	NotFound(recorder, nil)
	if !strings.Contains(recorder.Body.String(), "Rota não encontrada.") {
		t.Fatalf("%s", recorder.Body)
	}
}
