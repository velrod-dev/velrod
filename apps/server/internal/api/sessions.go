package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// sessionCookie names the cookie a session's token is in, as the contract's session security scheme does. The
// __Host- prefix keeps it to this host, sent over HTTPS only.
const sessionCookie = "__Host-velrod_session"

// errNotSignedIn means an operation that needs a session got a request without one.
var errNotSignedIn = errors.New("no one is signed in")

type sessionKey struct{}

// session is who a request is signed in as, and the token their cookie holds.
type session struct {
	user  users.User
	token string
}

// sessionFrom returns the session the request is signed in with, if it is.
func sessionFrom(ctx context.Context) (session, bool) {
	s, ok := ctx.Value(sessionKey{}).(session)
	return s, ok
}

// publicOperations are the operations the contract marks with security: [], which need no session, by operation ID
// in lowercase, as middleware gets the IDs with their first letter capitalized.
var publicOperations = sync.OnceValue(func() map[string]bool {
	spec, err := GetSwagger()
	if err != nil {
		// The contract is compiled in, so this only fails on a broken build
		panic(err)
	}
	public := make(map[string]bool)
	for _, item := range spec.Paths.Map() {
		for _, op := range item.Operations() {
			if op.Security != nil && len(*op.Security) == 0 {
				public[strings.ToLower(op.OperationID)] = true
			}
		}
	}
	return public
})

// requireSession reads the session a request's cookie holds, for the operation, and refuses the operations the
// contract says need one when there isn't one, or it has ended.
func requireSession(sessions SessionStore) StrictMiddlewareFunc {
	return func(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
		public := publicOperations()[strings.ToLower(operationID)]
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			if c, err := r.Cookie(sessionCookie); err == nil {
				u, err := sessions.SessionUser(ctx, c.Value)
				switch {
				case err == nil:
					ctx = context.WithValue(ctx, sessionKey{}, session{user: u, token: c.Value})
				case !errors.Is(err, users.ErrNoSession):
					return nil, err
				}
			}
			if _, ok := sessionFrom(ctx); !ok && !public {
				return nil, errNotSignedIn
			}
			return f(ctx, w, r, request)
		}
	}
}

// sessionCookieFor sets the session cookie to token, for as long as a session can last, or removes it when token is
// empty.
func sessionCookieFor(token string) *string {
	c := http.Cookie{Name: sessionCookie, Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		MaxAge: int(users.SessionLifetime.Seconds())}
	if token == "" {
		c.MaxAge = -1
	}
	v := c.String()
	return &v
}

// GetSession says who is signed in.
func (s *server) GetSession(ctx context.Context, _ GetSessionRequestObject) (GetSessionResponseObject, error) {
	signedIn, _ := sessionFrom(ctx)
	return GetSession200JSONResponse{User: toAPIUser(signedIn.user)}, nil
}

// SignIn checks the email and password, and starts a session in place of any the browser holds.
func (s *server) SignIn(ctx context.Context, req SignInRequestObject) (SignInResponseObject, error) {
	u, err := s.Credentials.Check(ctx, req.Body.Email, req.Body.Password)
	if throttled, ok := errors.AsType[*users.ThrottledError](err); ok {
		slog.Warn("too many sign-in attempts", "email", strings.ToLower(strings.TrimSpace(req.Body.Email)))
		retryAfter := int(math.Ceil(throttled.RetryAfter.Seconds()))
		p := problem(http.StatusTooManyRequests, "Too many attempts",
			"This email had too many sign-in attempts lately. Try again in "+prose.Plural((retryAfter+59)/60, "minute", "minutes")+".")
		return SignIn429ApplicationProblemPlusJSONResponse{TooManyAttemptsApplicationProblemPlusJSONResponse{Body: p,
			Headers: TooManyAttemptsResponseHeaders{RetryAfter: &retryAfter}}}, nil
	}
	if errors.Is(err, users.ErrWrongCredentials) {
		slog.Info("sign-in refused", "email", strings.ToLower(strings.TrimSpace(req.Body.Email)))
		p := problem(http.StatusUnauthorized, "Wrong email or password", "No account has this email and password. Check both, and try again.")
		return SignIn401ApplicationProblemPlusJSONResponse{WrongCredentialsApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	token, err := s.startSession(ctx, u)
	if err != nil {
		return nil, err
	}
	return SignIn201JSONResponse{Body: Session{User: toAPIUser(u)}, Headers: SignIn201ResponseHeaders{SetCookie: sessionCookieFor(token)}}, nil
}

// SignOut ends the session the browser holds, if any, and removes its cookie.
func (s *server) SignOut(ctx context.Context, _ SignOutRequestObject) (SignOutResponseObject, error) {
	if signedIn, ok := sessionFrom(ctx); ok {
		if err := s.Sessions.EndSession(ctx, signedIn.token); err != nil {
			return nil, err
		}
		slog.Info("signed out", "user", signedIn.user.ID)
	}
	return SignOut204Response{Headers: SignOut204ResponseHeaders{SetCookie: sessionCookieFor("")}}, nil
}

// startSession signs u in, ending the session the browser holds already, if any, so each sign-in starts afresh.
func (s *server) startSession(ctx context.Context, u users.User) (string, error) {
	if prior, ok := sessionFrom(ctx); ok {
		if err := s.Sessions.EndSession(ctx, prior.token); err != nil {
			return "", err
		}
	}
	token, err := s.Sessions.StartSession(ctx, u.ID)
	if err != nil {
		return "", err
	}
	slog.Info("signed in", "user", u.ID)
	return token, nil
}
