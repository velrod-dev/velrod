package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// sessionCookie names the cookie a session's token is in, as the contract's session security scheme does. The
// __Host- prefix keeps it to this host, sent over HTTPS only.
const sessionCookie = "__Host-velrod_session"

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
	return GetSession200JSONResponse(toAPISession(signedIn.user)), nil
}

// SignIn checks the email and password, and starts a session in place of any the browser holds.
func (s *server) SignIn(ctx context.Context, req SignInRequestObject) (SignInResponseObject, error) {
	checked, err := s.Credentials.Check(ctx, req.Body.Email, req.Body.Password)
	var started users.Session
	if err == nil {
		// Only while the password is still the one checked, as a reset since would otherwise leave the old one working
		started, err = s.Sessions.StartSession(ctx, checked)
	}
	if throttled, ok := errors.AsType[*users.ThrottledError](err); ok {
		slog.Warn("too many sign-in attempts", "email", strings.ToLower(strings.TrimSpace(req.Body.Email)))
		return SignIn429ApplicationProblemPlusJSONResponse{tooManyAttempts(throttled)}, nil
	}
	if errors.Is(err, users.ErrWrongCredentials) {
		slog.Info("sign-in refused", "email", strings.ToLower(strings.TrimSpace(req.Body.Email)))
		p := problem(http.StatusUnauthorized, "Wrong email or password", "No account has this email and password. Check both, and try again.")
		return SignIn401ApplicationProblemPlusJSONResponse{WrongCredentialsApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	in, err := s.signedIn(ctx, started)
	if err != nil {
		return nil, err
	}
	return SignIn201JSONResponse{in}, nil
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

// tooManyAttempts says how long until the email may try again.
func tooManyAttempts(throttled *users.ThrottledError) TooManyAttemptsApplicationProblemPlusJSONResponse {
	retryAfter := int(math.Ceil(throttled.RetryAfter.Seconds()))
	p := problem(http.StatusTooManyRequests, "Too many attempts",
		"This email had too many sign-in attempts lately. Try again in "+prose.Plural((retryAfter+59)/60, "minute", "minutes")+".")
	return TooManyAttemptsApplicationProblemPlusJSONResponse{Body: p, Headers: TooManyAttemptsResponseHeaders{RetryAfter: &retryAfter}}
}

// signedIn ends the session the browser held before started, if any, so each way in starts afresh, and is the answer
// every way in gives: who is signed in, with the new session's cookie.
func (s *server) signedIn(ctx context.Context, started users.Session) (SignedInJSONResponse, error) {
	if prior, ok := sessionFrom(ctx); ok {
		if err := s.Sessions.EndSession(ctx, prior.token); err != nil {
			return SignedInJSONResponse{}, err
		}
	}
	slog.Info("signed in", "user", started.User.ID)
	return SignedInJSONResponse{Body: toAPISession(started.User), Headers: SignedInResponseHeaders{SetCookie: sessionCookieFor(started.Token)}}, nil
}

// toAPISession is who is signed in, with what their role lets them do.
func toAPISession(u users.User) Session {
	permissions := make([]Permission, 0)
	for _, p := range u.Role.Permissions() {
		permissions = append(permissions, Permission(p))
	}
	return Session{User: toAPIUser(u), Permissions: permissions}
}
