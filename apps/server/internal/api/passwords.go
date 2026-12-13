package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// ChangePassword sets a new password on the signed-in person's account, given their current one, and ends their
// other sessions.
func (s *server) ChangePassword(ctx context.Context, req ChangePasswordRequestObject) (ChangePasswordResponseObject, error) {
	signedIn, _ := sessionFrom(ctx)
	// Counts against the email's sign-in attempts, so a session left open can't be used to guess the password
	_, err := s.Credentials.Check(ctx, signedIn.user.Email, req.Body.CurrentPassword)
	if throttled, ok := errors.AsType[*users.ThrottledError](err); ok {
		slog.Warn("too many attempts at the current password", "user", signedIn.user.ID)
		return ChangePassword429ApplicationProblemPlusJSONResponse{tooManyAttempts(throttled)}, nil
	}
	if errors.Is(err, users.ErrWrongCredentials) {
		// Not a 401, which would say the session had ended
		p := problem(http.StatusBadRequest, "Wrong password", "The current password isn't right. Check it, and try again.")
		p.Errors = &[]FieldError{{Field: "currentPassword", Message: "isn't your current password"}}
		return ChangePassword400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	err = s.Users.SetPassword(ctx, signedIn.user.ID, req.Body.Password, signedIn.token)
	if p, ok := invalidProblem("Invalid password", err); ok {
		return ChangePassword400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	// The account went since the request began, and its sessions with it
	if errors.Is(err, users.ErrNoUser) {
		return nil, errNotSignedIn
	}
	if err != nil {
		return nil, err
	}
	slog.Info("changed their password", "user", signedIn.user.ID)
	return ChangePassword204Response{}, nil
}

// CreatePasswordReset makes a link that sets a new password on someone's account, returning its token this once.
func (s *server) CreatePasswordReset(ctx context.Context, req CreatePasswordResetRequestObject) (CreatePasswordResetResponseObject, error) {
	reset, token, err := s.Users.MakeResetLink(ctx, req.UserID)
	if errors.Is(err, users.ErrNoUser) {
		return CreatePasswordReset404ApplicationProblemPlusJSONResponse{userNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	signedIn, _ := sessionFrom(ctx)
	slog.Info("made a password reset link", "by", signedIn.user.ID, "user", reset.User.ID)
	return CreatePasswordReset201JSONResponse{Reset: toAPIReset(reset), Token: token}, nil
}

// FindPasswordReset returns the open reset link a token opens, for whoever has it.
func (s *server) FindPasswordReset(ctx context.Context, req FindPasswordResetRequestObject) (FindPasswordResetResponseObject, error) {
	reset, err := s.Users.OpenReset(ctx, req.Body.Token)
	if errors.Is(err, users.ErrNoReset) {
		return FindPasswordReset404ApplicationProblemPlusJSONResponse{resetEnded()}, nil
	}
	if err != nil {
		return nil, err
	}
	return FindPasswordReset200JSONResponse(toAPIReset(reset)), nil
}

// ResetPassword sets a new password with a reset link, signing out every session of the account, then signs its
// owner in.
func (s *server) ResetPassword(ctx context.Context, req ResetPasswordRequestObject) (ResetPasswordResponseObject, error) {
	u, err := s.Users.ResetPassword(ctx, req.Body.Token, req.Body.Password)
	if errors.Is(err, users.ErrNoReset) {
		return ResetPassword404ApplicationProblemPlusJSONResponse{resetEnded()}, nil
	}
	if p, ok := invalidProblem("Invalid password", err); ok {
		return ResetPassword400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("reset their password with a link", "user", u.ID)
	token, err := s.startSession(ctx, u)
	if err != nil {
		return nil, err
	}
	return ResetPassword201JSONResponse{Body: toAPISession(u), Headers: ResetPassword201ResponseHeaders{SetCookie: sessionCookieFor(token)}}, nil
}

func resetEnded() ResetEndedApplicationProblemPlusJSONResponse {
	return ResetEndedApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Reset link ended",
		"This link was used or replaced, the password was changed since, or 24 hours have passed since it was made. Ask an admin for a new one."))
}

func toAPIReset(r users.Reset) PasswordReset {
	// pgx returns times in the server's local zone; the API always speaks UTC
	return PasswordReset{User: toAPIUser(r.User), ExpiresAt: r.ExpiresAt.UTC()}
}
