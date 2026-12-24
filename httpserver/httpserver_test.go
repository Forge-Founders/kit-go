package httpserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

func start(t *testing.T, handler http.Handler, grace time.Duration) (url string, stop context.CancelFunc, result <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- serve(ctx, New("", handler), listener, grace) }()
	return "http://" + listener.Addr().String(), cancel, done
}

func TestRequestInProgressFinishes(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	url, stop, result := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusAccepted)
	}), 5*time.Second)
	status := make(chan int, 1)
	go func() {
		response, err := http.Get(url)
		if err != nil {
			status <- 0
			return
		}
		_ = response.Body.Close()
		status <- response.StatusCode
	}()
	<-entered
	stop()
	select {
	case err := <-result:
		t.Fatalf("stopped before the request finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if got := <-status; got != http.StatusAccepted {
		t.Fatalf("status = %d", got)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestGraceLimitsTheWait(t *testing.T) {
	entered := make(chan struct{})
	url, stop, result := start(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}), 50*time.Millisecond)
	go func() {
		if response, err := http.Get(url); err == nil {
			_ = response.Body.Close()
		}
	}()
	<-entered
	stop()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("result = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server never stopped")
	}
}

func TestAddressInUse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if err := Run(context.Background(), New(listener.Addr().String(), nil), time.Second); err == nil {
		t.Fatal("the address conflict was hidden")
	}
}

func TestTimeoutsAreSet(t *testing.T) {
	server := New(":0", nil)
	if server.ReadHeaderTimeout == 0 || server.ReadTimeout == 0 || server.WriteTimeout == 0 || server.IdleTimeout == 0 {
		t.Fatalf("missing timeout: %+v", server)
	}
}
