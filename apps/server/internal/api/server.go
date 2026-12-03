// Package api serves Velrod's HTTP API, as described by packages/api/openapi.yaml.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/darseen/velrod/apps/server/internal/nodes"
	"github.com/darseen/velrod/apps/server/internal/sshkeys"
)

const (
	shutdownTimeout  = 10 * time.Second
	readinessTimeout = 2 * time.Second
)

// Pinger reports whether a dependency, such as the database pool, is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// NodeStore stores the nodes Velrod reaches over SSH.
type NodeStore interface {
	Create(ctx context.Context, n nodes.New) (nodes.Node, error)
	List(ctx context.Context) ([]nodes.Node, error)
}

// SSHKeyStore reads Velrod's own SSH key.
type SSHKeyStore interface {
	Get(ctx context.Context) (sshkeys.Key, error)
}

// server implements the operations of the OpenAPI contract.
type server struct {
	db      Pinger
	nodes   NodeStore
	sshKeys SSHKeyStore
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

// ListNodes returns every node, oldest first.
func (s *server) ListNodes(ctx context.Context, _ ListNodesRequestObject) (ListNodesResponseObject, error) {
	list, err := s.nodes.List(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]Node, len(list))
	for i, m := range list {
		items[i] = toAPINode(m)
	}
	return ListNodes200JSONResponse{Items: items}, nil
}

// CreateNode validates and stores a new node.
func (s *server) CreateNode(ctx context.Context, req CreateNodeRequestObject) (CreateNodeResponseObject, error) {
	n := nodes.New{Name: req.Body.Name, Address: req.Body.Address, SSHPort: 22, SSHUser: req.Body.SSHUser}
	if req.Body.SSHPort != nil {
		n.SSHPort = *req.Body.SSHPort
	}

	m, err := s.nodes.Create(ctx, n)
	if invalid, ok := errors.AsType[*nodes.ValidationError](err); ok {
		fields := make([]FieldError, len(invalid.Fields))
		for i, f := range invalid.Fields {
			fields[i] = FieldError{Field: f.Field, Message: f.Message}
		}
		p := problem(http.StatusBadRequest, "Invalid node", "Some fields are invalid.")
		p.Errors = &fields
		return CreateNode400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if conflict, ok := conflictField(err); ok {
		p := problem(http.StatusConflict, "Node already exists", err.Error())
		p.Errors = &[]FieldError{conflict}
		return CreateNode409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	return CreateNode201JSONResponse(toAPINode(m)), nil
}

// conflictField names the field that clashes with an existing node, so a form can mark it.
// Like validation messages, the message reads as a continuation of the field's name.
func conflictField(err error) (FieldError, bool) {
	switch {
	case errors.Is(err, nodes.ErrNameTaken):
		return FieldError{Field: "name", Message: "is already used by another node"}, true
	case errors.Is(err, nodes.ErrAddressTaken):
		return FieldError{Field: "address", Message: "is already used by another node on the same SSH port"}, true
	}
	return FieldError{}, false
}

// GetSSHKey returns the public half of Velrod's SSH key, for users to add to their nodes.
func (s *server) GetSSHKey(ctx context.Context, _ GetSSHKeyRequestObject) (GetSSHKeyResponseObject, error) {
	// The api creates the key before it starts serving, so a missing key is a server error
	k, err := s.sshKeys.Get(ctx)
	if err != nil {
		return nil, err
	}
	return GetSSHKey200JSONResponse{PublicKey: k.PublicKey, Fingerprint: k.Fingerprint, CreatedAt: k.CreatedAt.UTC()}, nil
}

func toAPINode(m nodes.Node) Node {
	return Node{
		ID:      m.ID,
		Name:    m.Name,
		Address: m.Address,
		SSHPort: m.SSHPort,
		SSHUser: m.SSHUser,
		// pgx returns times in the server's local zone; the API always speaks UTC
		CreatedAt: m.CreatedAt.UTC(),
	}
}

func problem(status int, title, detail string) Problem {
	return Problem{Status: status, Title: title, Detail: &detail}
}

func writeProblem(w http.ResponseWriter, p Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// NewHandler returns the HTTP handler with every operation of the contract registered.
func NewHandler(db Pinger, nodes NodeStore, sshKeys SSHKeyStore) http.Handler {
	return newHandler(&server{db: db, nodes: nodes, sshKeys: sshKeys})
}

func newHandler(impl StrictServerInterface) http.Handler {
	strict := NewStrictHandlerWithOptions(impl, nil, StrictHTTPServerOptions{
		// Malformed requests, such as a body that isn't JSON; the message describes the client's input
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeProblem(w, problem(http.StatusBadRequest, "Malformed request", err.Error()))
		},
		// The generated default writes err.Error() to the client, which can leak internals
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
			writeProblem(w, problem(http.StatusInternalServerError, "Internal server error", "Something went wrong on the server."))
		},
	})
	return Handler(strict)
}

// Serve listens on addr and serves the API until ctx is cancelled, then shuts down gracefully.
func Serve(ctx context.Context, addr string, db Pinger, nodes NodeStore, sshKeys SSHKeyStore) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serve(ctx, ln, NewHandler(db, nodes, sshKeys))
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
