package httpjson

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteError(t *testing.T) {
	cause := errors.New("password=hunter2")
	for name, test := range map[string]struct {
		err    error
		status int
		body   string
	}{
		"known":        {Error{Status: 409, Code: "SEAT_TAKEN", Message: "Seat taken", Err: cause}, 409, `{"message":"Seat taken","error_code":"SEAT_TAKEN"}`},
		"wrapped":      {fmt.Errorf("handler: %w", Error{Status: 404, Code: "X", Message: "m"}), 404, `{"message":"m","error_code":"X"}`},
		"extra":        {Error{Status: 400, Code: "X", Message: "m", Extra: map[string]any{"field": "email"}}, 400, `{"message":"m","error_code":"X","extra":{"field":"email"}}`},
		"defaults":     {Error{}, 500, `{"message":"Internal Server Error","error_code":"UNEXPECTED_ERROR"}`},
		"unknown":      {cause, 500, `{"message":"Something went wrong on our side.","error_code":"UNEXPECTED_ERROR"}`},
		"broken extra": {Error{Status: 400, Code: "X", Message: "m", Extra: map[string]any{"f": func() {}}}, 400, `{"message":"m","error_code":"X"}`},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			WriteError(recorder, test.err)
			if recorder.Code != test.status || recorder.Body.String() != test.body {
				t.Fatalf("%d %s", recorder.Code, recorder.Body)
			}
			if got := recorder.Header().Get("Content-Type"); got != "application/json" {
				t.Fatalf("content type = %q", got)
			}
		})
	}
	if !errors.Is(AsError(cause), cause) {
		t.Fatal("the cause is lost for logging")
	}
}

func TestWrite(t *testing.T) {
	recorder := httptest.NewRecorder()
	if err := Write(recorder, http.StatusCreated, map[string]int{"id": 7}); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != 201 || recorder.Body.String() != `{"id":7}` {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
	recorder = httptest.NewRecorder()
	if err := Write(recorder, http.StatusOK, func() {}); err == nil {
		t.Fatal("the encoding error was hidden")
	}
	if recorder.Code != 500 || recorder.Body.String() != `{"message":"Something went wrong on our side.","error_code":"ENCODING_FAILED"}` {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
}

func TestNotFound(t *testing.T) {
	recorder := httptest.NewRecorder()
	NotFound(recorder, nil)
	if recorder.Code != 404 || recorder.Body.String() != `{"message":"Route not found.","error_code":"ROUTE_NOT_FOUND"}` {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
}
