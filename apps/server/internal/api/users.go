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

// wrongSetupCode logs the attempt and says the code changes each time Velrod starts, so an older one from the log is
// the likely mistake.
func wrongSetupCode() WrongSetupCodeApplicationProblemPlusJSONResponse {
	slog.Warn("someone tried a wrong setup code")
	p := problem(http.StatusForbidden, "Wrong setup code", "The setup code isn't the one Velrod printed when it last started.")
	p.Errors = &[]FieldError{{Field: "setupCode", Message: "isn't the one Velrod printed when it last started"}}
	return WrongSetupCodeApplicationProblemPlusJSONResponse(p)
}

func hasAdmin() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, "Velrod has an admin", "Velrod already has an admin. Ask them to invite you."))
}

// CheckSetupCode says whether a setup code is the one from the API's log, before the admin's details are asked for.
func (s *server) CheckSetupCode(ctx context.Context, req CheckSetupCodeRequestObject) (CheckSetupCodeResponseObject, error) {
	err := s.FirstAdmin.Check(ctx, req.Body.SetupCode)
	switch {
	case errors.Is(err, users.ErrWrongSetupCode):
		return CheckSetupCode403ApplicationProblemPlusJSONResponse{wrongSetupCode()}, nil
	case errors.Is(err, users.ErrHasUsers):
		return CheckSetupCode409ApplicationProblemPlusJSONResponse{hasAdmin()}, nil
	case err != nil:
		return nil, err
	}
	return CheckSetupCode204Response{}, nil
}

// CreateFirstAdmin creates the first account, an admin, for whoever has the setup code from the API's log, and signs
// them in.
func (s *server) CreateFirstAdmin(ctx context.Context, req CreateFirstAdminRequestObject) (CreateFirstAdminResponseObject, error) {
	b := req.Body
	started, err := s.FirstAdmin.Create(ctx, b.SetupCode, users.New{Email: b.Email, Name: b.Name, Password: b.Password})
	if errors.Is(err, users.ErrWrongSetupCode) {
		return CreateFirstAdmin403ApplicationProblemPlusJSONResponse{wrongSetupCode()}, nil
	}
	if p, ok := invalidProblem("Invalid admin", err); ok {
		return CreateFirstAdmin400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, users.ErrHasUsers) {
		return CreateFirstAdmin409ApplicationProblemPlusJSONResponse{hasAdmin()}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("created the first admin", "user", started.User.ID)
	in, err := s.signedIn(ctx, started)
	if err != nil {
		return nil, err
	}
	return CreateFirstAdmin201JSONResponse{in}, nil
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

// ListUsers returns everyone with an account, by name.
func (s *server) ListUsers(ctx context.Context, _ ListUsersRequestObject) (ListUsersResponseObject, error) {
	list, err := s.Users.Users(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]User, len(list))
	for i, u := range list {
		items[i] = toAPIUser(u)
	}
	return ListUsers200JSONResponse{Items: items}, nil
}

// UpdateUser gives someone another role, from their next request on.
func (s *server) UpdateUser(ctx context.Context, req UpdateUserRequestObject) (UpdateUserResponseObject, error) {
	u, err := s.Users.ChangeRole(ctx, req.UserID, users.Role(req.Body.Role))
	if p, ok := invalidProblem("Invalid role", err); ok {
		return UpdateUser400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, users.ErrNoUser) {
		return UpdateUser404ApplicationProblemPlusJSONResponse{userNotFound()}, nil
	}
	if errors.Is(err, users.ErrLastAdmin) {
		return UpdateUser409ApplicationProblemPlusJSONResponse{lastAdmin()}, nil
	}
	if err != nil {
		return nil, err
	}
	signedIn, _ := sessionFrom(ctx)
	slog.Info("changed a role", "by", signedIn.user.ID, "user", u.ID, "role", u.Role)
	return UpdateUser200JSONResponse(toAPIUser(u)), nil
}

// DeleteUser removes someone's account, signing them out everywhere.
func (s *server) DeleteUser(ctx context.Context, req DeleteUserRequestObject) (DeleteUserResponseObject, error) {
	err := s.Users.Remove(ctx, req.UserID)
	if errors.Is(err, users.ErrNoUser) {
		return DeleteUser404ApplicationProblemPlusJSONResponse{userNotFound()}, nil
	}
	if errors.Is(err, users.ErrLastAdmin) {
		return DeleteUser409ApplicationProblemPlusJSONResponse{lastAdmin()}, nil
	}
	if err != nil {
		return nil, err
	}
	signedIn, _ := sessionFrom(ctx)
	slog.Info("removed an account", "by", signedIn.user.ID, "user", req.UserID)
	return DeleteUser204Response{}, nil
}

// ListInvites returns the open invitations, newest first.
func (s *server) ListInvites(ctx context.Context, _ ListInvitesRequestObject) (ListInvitesResponseObject, error) {
	list, err := s.Users.Invites(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]Invite, len(list))
	for i, invite := range list {
		items[i] = toAPIInvite(invite)
	}
	return ListInvites200JSONResponse{Items: items}, nil
}

// CreateInvite makes an invitation from the signed-in admin, returning the token for its link this once.
func (s *server) CreateInvite(ctx context.Context, req CreateInviteRequestObject) (CreateInviteResponseObject, error) {
	signedIn, _ := sessionFrom(ctx)
	invite, token, err := s.Users.Invite(ctx, signedIn.user.ID, users.NewInvite{Email: req.Body.Email, Role: users.Role(req.Body.Role)})
	if p, ok := invalidProblem("Invalid invitation", err); ok {
		return CreateInvite400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, users.ErrEmailTaken) {
		p := problem(http.StatusConflict, "Has an account", "Someone already has an account with this email.")
		p.Errors = &[]FieldError{{Field: "email", Message: "already has an account"}}
		return CreateInvite409ApplicationProblemPlusJSONResponse{EmailTakenApplicationProblemPlusJSONResponse(p)}, nil
	}
	// They stopped being an admin since the request began
	if errors.Is(err, users.ErrNotAdmin) {
		p := forbiddenProblem(users.PermissionAdminister)
		return CreateInvite403ApplicationProblemPlusJSONResponse{ForbiddenApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("invited someone", "by", signedIn.user.ID, "invite", invite.ID, "role", invite.Role)
	return CreateInvite201JSONResponse{Invite: toAPIInvite(invite), Token: token}, nil
}

// WithdrawInvite ends an open invitation, so its link stops working.
func (s *server) WithdrawInvite(ctx context.Context, req WithdrawInviteRequestObject) (WithdrawInviteResponseObject, error) {
	err := s.Users.Withdraw(ctx, req.InviteID)
	if errors.Is(err, users.ErrNoInvite) {
		p := problem(http.StatusNotFound, "Invitation not found",
			"This invitation isn't open any more: it was used, withdrawn or replaced. Reload the page to see the open ones.")
		return WithdrawInvite404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	signedIn, _ := sessionFrom(ctx)
	slog.Info("withdrew an invitation", "by", signedIn.user.ID, "invite", req.InviteID)
	return WithdrawInvite204Response{}, nil
}

// FindInvite returns the open invitation a link's token opens, for whoever has it.
func (s *server) FindInvite(ctx context.Context, req FindInviteRequestObject) (FindInviteResponseObject, error) {
	invite, err := s.Users.OpenInvite(ctx, req.Body.Token)
	if errors.Is(err, users.ErrNoInvite) {
		return FindInvite404ApplicationProblemPlusJSONResponse{inviteEnded()}, nil
	}
	if err != nil {
		return nil, err
	}
	return FindInvite200JSONResponse(toAPIInvite(invite)), nil
}

// AcceptInvite makes the account an invitation is for, with the name and password its holder sets, and signs them in.
func (s *server) AcceptInvite(ctx context.Context, req AcceptInviteRequestObject) (AcceptInviteResponseObject, error) {
	b := req.Body
	started, err := s.Users.Join(ctx, b.Token, users.Joining{Name: b.Name, Password: b.Password})
	if errors.Is(err, users.ErrNoInvite) {
		return AcceptInvite404ApplicationProblemPlusJSONResponse{inviteEnded()}, nil
	}
	if p, ok := invalidProblem("Invalid account", err); ok {
		return AcceptInvite400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.Info("joined by invitation", "user", started.User.ID, "role", started.User.Role)
	in, err := s.signedIn(ctx, started)
	if err != nil {
		return nil, err
	}
	return AcceptInvite201JSONResponse{in}, nil
}

func userNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Account not found",
		"This account no longer exists; another admin may have removed it. Reload the page to see who has one."))
}

func lastAdmin() LastAdminApplicationProblemPlusJSONResponse {
	return LastAdminApplicationProblemPlusJSONResponse(problem(http.StatusConflict, "Velrod needs an admin",
		"This is Velrod's only admin, and it always keeps one. Make someone else an admin first."))
}

func inviteEnded() InviteEndedApplicationProblemPlusJSONResponse {
	return InviteEndedApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Invitation ended",
		"This invitation was used, replaced or withdrawn, or seven days have passed since it was made. Ask an admin to invite you again."))
}

func toAPIInvite(i users.Invite) Invite {
	return Invite{
		ID:        i.ID,
		Email:     i.Email,
		Role:      Role(i.Role),
		InvitedBy: i.InvitedBy,
		// pgx returns times in the server's local zone; the API always speaks UTC
		CreatedAt: i.CreatedAt.UTC(),
		ExpiresAt: i.ExpiresAt.UTC(),
	}
}
