// Package httpserver starts an http.Server with safe timeouts and stops it
// without cutting requests in progress.
package httpserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// New returns a server with timeouts set. Change its fields before Run when a
// route needs other limits, such as WriteTimeout for streaming.
func New(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// Run serves until ctx ends, then waits up to grace for requests in progress.
// It returns nil after a clean stop. Hijacked connections, such as WebSockets,
// are not waited for.
func Run(ctx context.Context, server *http.Server, grace time.Duration) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", server.Addr)
	if err != nil {
		return err
	}
	return serve(ctx, server, listener, grace)
}

func serve(ctx context.Context, server *http.Server, listener net.Listener, grace time.Duration) error {
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	if err := server.Shutdown(stopping); err != nil {
		return errors.Join(err, server.Close())
	}
	return nil
}
