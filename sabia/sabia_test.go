package sabia

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type received struct {
	path   string
	header http.Header
	body   string
}

// fake answers each request with the next response and repeats the last one.
func fake(t *testing.T, config Config, responses ...func(http.ResponseWriter)) (*Client, *[]received) {
	t.Helper()
	var requests []received
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests = append(requests, received{r.URL.String(), r.Header, string(body)})
		responses[min(len(requests), len(responses))-1](w)
	}))
	t.Cleanup(server.Close)
	config.BaseURL = server.URL + "/"
	client, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	return client, &requests
}

func answer(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestSend(t *testing.T) {
	client, requests := fake(t, Config{APIKey: "key"}, answer(202, `{"delivery_id":"d1","status":"queued"}`))
	id, err := client.Send(context.Background(), "order-42-confirmation", Message{
		Channel: "email", To: "ana@example.com", Template: "orders.confirmed", Data: map[string]any{"code": "42"},
	})
	if err != nil || id != "d1" {
		t.Fatalf("Send = %q, %v", id, err)
	}
	got := (*requests)[0]
	if got.path != "/v1/messages" || got.header.Get("Authorization") != "Bearer key" || got.header.Get("Idempotency-Key") != "order-42-confirmation" {
		t.Fatalf("request = %+v", got)
	}
	if got.body != `{"channel":"email","to":"ana@example.com","template":"orders.confirmed","data":{"code":"42"}}` {
		t.Fatalf("body = %s", got.body)
	}
	if _, err := client.Send(context.Background(), "k", Message{Channel: "discord", Template: "alert"}); err != nil {
		t.Fatal(err)
	}
	if got := (*requests)[1].body; got != `{"channel":"discord","template":"alert","data":{}}` {
		t.Fatalf("body = %s", got)
	}
}

func TestPublish(t *testing.T) {
	client, requests := fake(t, Config{TopicToken: "topic"}, answer(200, `{"id":"m1"}`))
	title := "Pedido não pago\r\nX-Injected: 1 " + strings.Repeat("ção", 40)
	id, err := client.Publish(context.Background(), "order-42", Push{
		Topic: "orders", Title: title, Text: "Olá", Priority: "high", Tags: []string{"a", "b"}, Click: "https://example.com/42",
	})
	if err != nil || id != "m1" {
		t.Fatalf("Publish = %q, %v", id, err)
	}
	got := (*requests)[0]
	decoded, err := new(mime.WordDecoder).DecodeHeader(got.header.Get("Title"))
	if err != nil || decoded != title || got.header.Get("X-Injected") != "" {
		t.Fatalf("title = %q, %v", decoded, err)
	}
	if got.path != "/t/orders" || got.body != "Olá" || got.header.Get("Tags") != "a,b" || got.header.Get("Priority") != "high" ||
		got.header.Get("Click") != "https://example.com/42" || got.header.Get("Authorization") != "Bearer topic" {
		t.Fatalf("request = %+v", got)
	}
}

func TestRetryUsesTheSameKey(t *testing.T) {
	client, requests := fake(t, Config{APIKey: "key", Attempts: 3},
		answer(503, ``), answer(429, `{"error_code":"RATE_LIMITED"}`), answer(202, `{"delivery_id":"d1"}`))
	if id, err := client.Send(context.Background(), "event-1", Message{}); err != nil || id != "d1" {
		t.Fatalf("Send = %q, %v", id, err)
	}
	for _, request := range *requests {
		if request.header.Get("Idempotency-Key") != "event-1" || request.body != (*requests)[0].body {
			t.Fatalf("request changed: %+v", request)
		}
	}
	if len(*requests) != 3 {
		t.Fatalf("requests = %d", len(*requests))
	}
}

func TestFailures(t *testing.T) {
	limited := func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "3600")
		answer(429, `{"error_code":"RATE_LIMITED"}`)(w)
	}
	for name, test := range map[string]struct {
		response  func(http.ResponseWriter)
		want      Error
		retryable bool
		requests  int
	}{
		"invalid":     {answer(422, `{"error_code":"INVALID_PARAMS"}`), Error{Status: 422, Code: "INVALID_PARAMS"}, false, 1},
		"not json":    {answer(404, `<html>`), Error{Status: 404}, false, 1},
		"long wait":   {limited, Error{Status: 429, Code: "RATE_LIMITED", RetryAfter: time.Hour}, true, 1},
		"unavailable": {answer(500, ``), Error{Status: 500}, true, 2},
		"no id":       {answer(202, `{}`), Error{Status: 202, Code: "UNEXPECTED_RESPONSE"}, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			client, requests := fake(t, Config{APIKey: "key", Attempts: 2}, test.response)
			_, err := client.Send(context.Background(), "k", Message{})
			var got *Error
			if !errors.As(err, &got) || *got != test.want || got.Retryable() != test.retryable || len(*requests) != test.requests {
				t.Fatalf("error = %#v after %d requests", err, len(*requests))
			}
		})
	}
}

func TestNetworkFailureIsRetryable(t *testing.T) {
	client, err := New(Config{BaseURL: "http://127.0.0.1:1", APIKey: "example-secret"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Send(context.Background(), "k", Message{})
	var got *Error
	if !errors.As(err, &got) || !got.Retryable() || strings.Contains(err.Error(), "example-secret") {
		t.Fatalf("error = %v", err)
	}
}

func TestCancelStopsTheWait(t *testing.T) {
	client, _ := fake(t, Config{APIKey: "key", Attempts: 10}, func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "20")
		w.WriteHeader(503)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := client.Send(ctx, "k", Message{}); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("Send = %v after %s", err, time.Since(start))
	}
}

func TestInvalidUse(t *testing.T) {
	for _, config := range []Config{
		{APIKey: "key"}, {BaseURL: "http://example.com", APIKey: "key"}, {BaseURL: "https://user:pass@example.com", APIKey: "key"},
		{BaseURL: "https://example.com"}, {BaseURL: "ftp://localhost", APIKey: "key"},
	} {
		if _, err := New(config); err == nil {
			t.Errorf("%+v was accepted", config)
		}
	}
	client, requests := fake(t, Config{APIKey: "key"}, answer(202, `{"delivery_id":"d"}`))
	for _, key := range []string{"", "a\nb", "ação", strings.Repeat("a", 256)} {
		if _, err := client.Send(context.Background(), key, Message{}); err == nil {
			t.Errorf("key %q was accepted", key)
		}
	}
	if _, err := client.Publish(context.Background(), "k", Push{Topic: "t", Text: "x"}); err == nil {
		t.Error("Publish worked without a token")
	}
	push, _ := fake(t, Config{TopicToken: "t"}, answer(200, `{"id":"m"}`))
	if _, err := push.Send(context.Background(), "k", Message{}); err == nil {
		t.Error("Send worked without a key")
	}
	if _, err := push.Publish(context.Background(), "k", Push{Text: "x"}); err == nil {
		t.Error("Publish worked without a topic")
	}
	if len(*requests) != 0 {
		t.Errorf("%d invalid requests were sent", len(*requests))
	}
}
