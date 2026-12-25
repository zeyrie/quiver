// Command quiver-server runs the Quiver server (API, console, jobs) and its admin tooling.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/zeyrie/quiver/internal/api"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/config"
	"github.com/zeyrie/quiver/internal/logging"
	"github.com/zeyrie/quiver/internal/server"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/version"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := rootCmd().ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "quiver-server",
		Short:         "Quiver server",
		Version:       version.String(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	serve := serveCmd()
	root.RunE = serve.RunE // `quiver-server` with no subcommand serves
	root.AddCommand(serve, migrateCmd(), openapiCmd(), adminCmd())
	return root
}

func serveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Apply database migrations and start the server (the default)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, logger, err := load(os.Stdout, config.Options{RequireMasterKey: true, RequireMail: true})
			if err != nil {
				return err
			}
			return server.Run(cmd.Context(), cfg, logger)
		},
	}
}

func migrateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "migrate",
		Short: "Apply database migrations and exit",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, logger, err := load(os.Stdout, config.Options{})
			if err != nil {
				return err
			}
			pool, err := store.Open(cmd.Context(), cfg.DatabaseURL)
			if err != nil {
				return err
			}
			defer pool.Close()
			return store.Migrate(cmd.Context(), pool, logger)
		},
	}
}

func openapiCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "openapi",
		Short: "Print the OpenAPI document (YAML) without starting the server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			spec, err := api.Spec()
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(spec)
			return err
		},
	}
}

func adminCmd() *cobra.Command {
	admin := &cobra.Command{Use: "admin", Short: "Administrative commands"}
	admin.AddCommand(genMasterKeyCmd(), createOwnerCmd(), createUserCmd(), loginLinkCmd(), resetTOTPCmd())
	return admin
}

// withAuth runs fn with the sign-in service on the configured database. Logs go to stderr, so stdout holds only
// what the command prints.
func withAuth(cmd *cobra.Command, fn func(*auth.Service) error) error {
	cfg, logger, err := load(os.Stderr, config.Options{RequireMasterKey: true})
	if err != nil {
		return err
	}
	pool, err := store.Open(cmd.Context(), cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := store.Migrate(cmd.Context(), pool, logger); err != nil {
		return err
	}
	st, err := store.New(pool)
	if err != nil {
		return err
	}
	svc, err := server.NewAuth(cmd.Context(), cfg, logger, st, nil)
	if err != nil {
		return err
	}
	return fn(svc)
}

func userFlags(cmd *cobra.Command, username, email *string) {
	cmd.Flags().StringVar(username, "username", "", "username: lower-case letters, digits, - and _ (required)")
	cmd.Flags().StringVar(email, "email", "", "email address that sign-in links go to (required)")
	_ = cmd.MarkFlagRequired("username")
	_ = cmd.MarkFlagRequired("email")
}

func printSetupLink(cmd *cobra.Command, created auth.Created) error {
	_, err := fmt.Fprintf(cmd.OutOrStdout(),
		"Created %s (%s, %s).\n\nSend them this one-time setup link (valid for %s). It sets up TOTP and signs in:\n\n%s\n",
		created.User.Username, created.User.Email, created.User.Role, auth.SetupLinkLifetime, created.SetupLink)
	return err
}

func createOwnerCmd() *cobra.Command {
	var username, email string
	cmd := &cobra.Command{
		Use:   "create-owner",
		Short: "Create the first user, the server admin, and print their setup link",
		Long: "Create the owner (server admin) and print a one-time setup link, valid for 24 hours.\n" +
			"Refuses if the server has an owner already.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAuth(cmd, func(svc *auth.Service) error {
				created, err := svc.CreateOwner(cmd.Context(), username, email)
				if err != nil {
					return err
				}
				return printSetupLink(cmd, created)
			})
		},
	}
	userFlags(cmd, &username, &email)
	return cmd
}

func createUserCmd() *cobra.Command {
	var username, email string
	cmd := &cobra.Command{
		Use:   "create-user",
		Short: "Create a regular user (member) and print their setup link",
		Long:  "Create a member and print a one-time setup link, valid for 24 hours, to send them.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAuth(cmd, func(svc *auth.Service) error {
				created, err := svc.CreateMember(cmd.Context(), username, email)
				if err != nil {
					return err
				}
				return printSetupLink(cmd, created)
			})
		},
	}
	userFlags(cmd, &username, &email)
	return cmd
}

func loginLinkCmd() *cobra.Command {
	var username string
	cmd := &cobra.Command{
		Use:   "login-link",
		Short: "Print a one-time sign-in link for a user (break-glass; still asks for TOTP)",
		Long: "Print a one-time sign-in link, valid for 10 minutes, for when the user's inbox is unavailable.\n" +
			"Signing in with it still needs a TOTP or recovery code.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAuth(cmd, func(svc *auth.Service) error {
				link, err := svc.IssueLoginLink(cmd.Context(), username)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "One-time sign-in link for %s (valid for %s):\n\n%s\n",
					username, auth.LoginLinkLifetime, link)
				return err
			})
		},
	}
	cmd.Flags().StringVar(&username, "username", "", "the user to sign in (required)")
	_ = cmd.MarkFlagRequired("username")
	return cmd
}

func resetTOTPCmd() *cobra.Command {
	var username string
	cmd := &cobra.Command{
		Use:   "reset-totp",
		Short: "Clear a user's TOTP and recovery codes, end their sessions, and print a new setup link",
		Long: "Clear a user's TOTP and recovery codes, end their sessions and use up their open links.\n" +
			"Prints a fresh setup link (valid for 24 hours) to send them for setting up TOTP again.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withAuth(cmd, func(svc *auth.Service) error {
				link, err := svc.ResetTOTP(cmd.Context(), username)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(),
					"TOTP reset for %s. Send them this one-time setup link (valid for %s) to set it up again:\n\n%s\n",
					username, auth.SetupLinkLifetime, link)
				return err
			})
		},
	}
	cmd.Flags().StringVar(&username, "username", "", "the user whose TOTP to reset (required)")
	_ = cmd.MarkFlagRequired("username")
	return cmd
}

func genMasterKeyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "gen-master-key",
		Short: "Print a new random master key for " + config.EnvMasterKey,
		Long: "Print a new random master key (32 bytes, base64) and nothing else.\n" +
			"Save it outside the server (password manager or paper) before using it: without it TOTP secrets can't be decrypted and every user must set up TOTP again.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			key, err := config.NewMasterKey()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), key)
			return err
		},
	}
}

func load(logOut io.Writer, opts config.Options) (*config.Config, *slog.Logger, error) {
	cfg, err := config.Load(opts)
	if err != nil {
		return nil, nil, err
	}
	return cfg, logging.New(logOut, cfg.LogFormat, cfg.LogLevel), nil
}
