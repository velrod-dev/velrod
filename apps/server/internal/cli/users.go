package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/velrod-dev/velrod/apps/server/internal/database"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
)

// The address browsers reach Velrod at through the SSH tunnel the README describes
const defaultURL = "https://localhost:8443"

func newUsersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "users",
		Short: "Help the people who sign in to Velrod",
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newResetPasswordCmd())
	return cmd
}

func newResetPasswordCmd() *cobra.Command {
	var base string
	cmd := &cobra.Command{
		Use:   "reset-password EMAIL",
		Short: "Print a link that sets a new password on an account",
		Long: "Print a link that sets a new password on the account with EMAIL, for anyone locked out, the last admin " +
			"included. Run it where the API runs, as with \"docker compose exec api /velrod users reset-password " +
			"ada@example.com\". The link works once, for 24 hours, and replaces any open one; using it signs out every " +
			"session of the account. Reads the database connection from DATABASE_URL.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := linkBase(base); err != nil {
				return err
			}
			dbURL, err := database.URLFromEnv()
			if err != nil {
				return err
			}
			pool, err := database.Connect(cmd.Context(), dbURL, "velrod-users")
			if err != nil {
				return err
			}
			defer pool.Close()
			return printResetLink(cmd.Context(), users.NewStore(pool), cmd.OutOrStdout(), args[0], base)
		},
	}
	cmd.Flags().StringVar(&base, "url", defaultURL, "the address browsers reach Velrod at, which the link starts with")
	return cmd
}

// printResetLink makes a reset link for the account with email and writes it to w, starting with base.
func printResetLink(ctx context.Context, store *users.Store, w io.Writer, email, base string) error {
	start, err := linkBase(base)
	if err != nil {
		return err
	}
	u, err := store.ByEmail(ctx, email)
	if errors.Is(err, users.ErrNoUser) {
		return fmt.Errorf("no one has an account with the email %s", strings.TrimSpace(email))
	}
	if err != nil {
		return err
	}
	reset, token, err := store.MakeResetLink(ctx, u.ID)
	if err != nil {
		return err
	}
	slog.Info("made a password reset link on the command line", "user", u.ID)
	_, err = fmt.Fprintf(w, "A password reset link for %s (%s), which works once, until %s:\n\n%s/reset#%s\n\n"+
		"If you reach Velrod at another address, open the link there: the part from /reset on stays the same.\n",
		u.Name, u.Email, reset.ExpiresAt.UTC().Format("2 Jan 2006 15:04 MST"), start, token)
	return err
}

// linkBase checks base is an https address with no more than a path, and returns it without a trailing slash.
func linkBase(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("--url must be the https address browsers reach Velrod at, like %s, not %q", defaultURL, base)
	}
	return strings.TrimSuffix(base, "/"), nil
}
