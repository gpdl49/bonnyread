package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const serviceAccountUsage = "usage: bonnyread admin create-service-account --preset metrics|automation [--name NAME] [--key-file PATH]"
const adminUsage = serviceAccountUsage + "\n" + resetPasswordUsage

// runAdminCommand implements the operator commands (API-094).
func runAdminCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "create-service-account":
			return runCreateServiceAccount(ctx, args[1:], stdout, stderr)
		case "reset-password":
			return runResetPassword(ctx, args[1:], os.Stdin, stdout, stderr)
		}
	}
	return errors.New(adminUsage)
}

func runCreateServiceAccount(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("admin create-service-account", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	preset := flags.String("preset", "", "metrics or automation (IAM-074)")
	name := flags.String("name", "", "service account name (default: Metrics scraper or Automation)")
	keyFile := flags.String("key-file", "", "register this brk_ API key instead of generating one (idempotent)")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *preset == "" {
		return errors.New(serviceAccountUsage)
	}
	if *name == "" {
		*name = map[string]string{"metrics": "Metrics scraper", "automation": "Automation"}[*preset]
	}
	var supplied string
	if *keyFile != "" {
		raw, err := os.ReadFile(*keyFile)
		if err != nil {
			return fmt.Errorf("read --key-file: %w", err)
		}
		supplied = strings.TrimRight(string(raw), "\r\n")
	}
	database, err := adminDatabaseConfig()
	if err != nil {
		return err
	}
	db, err := store.OpenConfigured(ctx, stateDirectory(), database, store.BackupOptions{})
	if err != nil {
		return err
	}
	defer db.Close()
	key, err := identity.ProvisionServiceAccountKey(ctx, identity.NewAuditTransaction(db, httpapi.AuditMetadata), *name, *preset, supplied)
	if err != nil {
		return err
	}
	switch {
	case supplied == "":
		fmt.Fprintln(stdout, key.Secret)
		fmt.Fprintf(stderr, "Created service account %q with a non-expiring %s key; it is shown only once.\n", *name, *preset)
	case key.Created:
		fmt.Fprintf(stderr, "Registered the supplied key for service account %q.\n", *name)
	default:
		fmt.Fprintf(stderr, "The supplied key is already registered for service account %q.\n", *name)
	}
	return nil
}
