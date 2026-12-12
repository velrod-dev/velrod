package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// GetFirstAdmin says whether Velrod needs its first admin, as it does until someone has an account.
func (s *server) GetFirstAdmin(ctx context.Context, _ GetFirstAdminRequestObject) (GetFirstAdminResponseObject, error) {
	needed, err := s.FirstAdmin.Needed(ctx)
	if err != nil {
		return nil, err
	}
	return GetFirstAdmin200JSONResponse{Needed: needed}, nil
}

// CreateFirstAdmin creates the first account, an admin, for whoever has the setup code from the API's log, and signs
// them in.
func (s *server) CreateFirstAdmin(ctx context.Context, req CreateFirstAdminRequestObject) (CreateFirstAdminResponseObject, error) {
	b := req.Body
	u, err := s.FirstAdmin.Create(ctx, b.SetupCode, users.New{Email: b.Email, Name: b.Name, Password: b.Password})
	if errors.Is(err, users.ErrWrongSetupCode) {
		slog.Warn("someone tried to create the first admin with a wrong setup code")
		// It changes each time Velrod starts, so an older one from the log is the likely mistake
		p := problem(http.StatusForbidden, "Wrong setup code", "The setup code isn't the one Velrod printed when it last started.")
		p.Errors = &[]FieldError{{Field: "setupCode", Message: "isn't the one Velrod printed when it last started"}}
		return CreateFirstAdmin403ApplicationProblemPlusJSONResponse{WrongSetupCodeApplicationProblemPlusJSONResponse(p)}, nil
	}
	if p, ok := invalidProblem("Invalid admin", err); ok {
		return CreateFirstAdmin400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, users.ErrHasUsers) {
		p := problem(http.StatusConflict, "Velrod has an admin", "Velrod already has an admin. Ask them to invite you.")
		return CreateFirstAdmin409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("created the first admin", "user", u.ID)
	token, err := s.startSession(ctx, u)
	if err != nil {
		return nil, err
	}
	return CreateFirstAdmin201JSONResponse{Body: Session{User: toAPIUser(u)}, Headers: CreateFirstAdmin201ResponseHeaders{SetCookie: sessionCookieFor(token)}}, nil
}

func toAPIUser(u users.User) User {
	return User{
		ID:    u.ID,
		Email: u.Email,
		Name:  u.Name,
		Role:  Role(u.Role),
		// pgx returns times in the server's local zone; the API always speaks UTC
		CreatedAt: u.CreatedAt.UTC(),
	}
}
