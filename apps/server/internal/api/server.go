// Package api serves Yore's HTTP API, as described by packages/api/openapi.yaml.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"
)

const (
	shutdownTimeout  = 10 * time.Second
	readinessTimeout = 2 * time.Second
)

// Pinger reports whether a dependency, such as the database pool, is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// server implements the operations of the OpenAPI contract.
type server struct {
	db Pinger
}

var _ StrictServerInterface = (*server)(nil)

// GetLiveness reports that the process is up, regardless of its dependencies.
func (s *server) GetLiveness(context.Context, GetLivenessRequestObject) (GetLivenessResponseObject, error) {
	return GetLiveness200TextResponse("ok"), nil
}

// GetReadiness reports whether the process can do useful work, which needs the database.
func (s *server) GetReadiness(ctx context.Context, _ GetReadinessRequestObject) (GetReadinessResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		slog.Warn("readiness check failed", "err", err)
		return GetReadiness503TextResponse("database unavailable"), nil
	}
	return GetReadiness200TextResponse("ok"), nil
}

// NewHandler returns the HTTP handler with every operation of the contract registered.
func NewHandler(db Pinger) http.Handler {
	return newHandler(&server{db: db})
}

func newHandler(impl StrictServerInterface) http.Handler {
	strict := NewStrictHandlerWithOptions(impl, nil, StrictHTTPServerOptions{
		// The generated default writes err.Error() to the client, which can leak internals
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		},
	})
	return Handler(strict)
}

// Serve listens on addr and serves the API until ctx is cancelled, then shuts down gracefully.
func Serve(ctx context.Context, addr string, db Pinger) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serve(ctx, ln, NewHandler(db))
}

func serve(ctx context.Context, ln net.Listener, handler http.Handler) error {
	srv := &http.Server{
		Handler: handler,
		// No WriteTimeout: live log streams (SSE) keep responses open for a long time
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	slog.Info("api listening", "addr", ln.Addr().String())

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	// Let in-flight requests finish, but don't hang forever
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	slog.Info("api stopped")
	return nil
}
