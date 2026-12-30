package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"golang.org/x/term"
)

const resetPasswordUsage = "usage: bonnyread admin reset-password [--username NAME] [--password-file PATH]"

func runResetPassword(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("admin reset-password", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	username := flags.String("username", "", "enabled human Owner username")
	passwordFile := flags.String("password-file", "", "read the new password from PATH, or - for stdin")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New(resetPasswordUsage)
	}

	password, err := readResetPassword(*passwordFile, stdin, stderr)
	if err != nil {
		return err
	}
	defer clear(password)
	if err := identity.CheckOfflinePasswordPolicy(string(password)); err != nil {
		return err
	}
	result, err := resetOwnerPassword(ctx, *username, password)
	if err != nil {
		if refusal, ok := errors.AsType[*identity.Problem](err); ok {
			return errors.New(refusal.Detail)
		}
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Reset password for Owner %q. Sessions and paired devices were revoked.\n", result.Username); err != nil {
		return err
	}
	if result.TOTPEnabled {
		_, err = fmt.Fprintln(stdout, "Two-step verification still applies.")
	}
	return err
}

func readResetPassword(path string, stdin io.Reader, prompts io.Writer) ([]byte, error) {
	if path == "" {
		file, ok := stdin.(*os.File)
		if !ok || !term.IsTerminal(int(file.Fd())) {
			return nil, errors.New("a terminal or --password-file PATH is required (use - for stdin)")
		}
		fd := int(file.Fd())
		first, err := promptResetPassword(prompts, fd, "New password: ")
		if err != nil {
			return nil, err
		}
		second, err := promptResetPassword(prompts, fd, "Confirm new password: ")
		defer clear(second)
		if err != nil {
			clear(first)
			return nil, err
		}
		if !bytes.Equal(first, second) {
			clear(first)
			return nil, errors.New("the passwords do not match")
		}
		return first, nil
	}

	source := stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("read --password-file: %w", err)
		}
		defer file.Close()
		source = file
	}
	// Allow a 1024-byte password followed by a final CRLF.
	password, err := io.ReadAll(io.LimitReader(source, 1027))
	if err != nil {
		clear(password)
		return nil, errors.New("could not read --password-file")
	}
	password = bytes.TrimSuffix(password, []byte("\n"))
	password = bytes.TrimSuffix(password, []byte("\r"))
	return password, nil
}

func promptResetPassword(out io.Writer, fd int, prompt string) ([]byte, error) {
	if _, err := fmt.Fprint(out, prompt); err != nil {
		return nil, err
	}
	password, err := term.ReadPassword(fd)
	_, _ = fmt.Fprintln(out)
	if err != nil {
		clear(password)
		return nil, errors.New("could not read the password from the terminal")
	}
	return password, nil
}

func resetOwnerPassword(ctx context.Context, username string, password []byte) (identity.OwnerPasswordResetResult, error) {
	database, err := adminDatabaseConfig()
	if err != nil {
		return identity.OwnerPasswordResetResult{}, err
	}
	state := stateDirectory()
	db, err := store.OpenConfigured(ctx, state, database.WithoutMigrations(), store.BackupOptions{})
	if errors.Is(err, storage.ErrWriterActive) && !database.IsPostgres() {
		return requestLocalOwnerReset(ctx, state, httpapi.LocalOwnerResetInput{Username: username, Password: password})
	}
	if err != nil {
		return identity.OwnerPasswordResetResult{}, err
	}
	defer db.Close()
	cfg := make(bootstrapConfig)
	for _, name := range []string{"BONNYREAD_ARGON2_MEMORY_KIB", "BONNYREAD_ARGON2_TIME", "BONNYREAD_ARGON2_PARALLELISM"} {
		setting, err := readBootstrap(name, os.LookupEnv)
		if err != nil {
			return identity.OwnerPasswordResetResult{}, err
		}
		cfg[name] = setting
	}
	service := identity.NewService(db, identity.NewAuditTransaction(db, httpapi.AuditMetadata), identity.ServiceInputs{
		PasswordHash: passwordHashConfig(cfg), Metadata: httpapi.AuditMetadata, Now: time.Now,
		CloseSessions: httpapi.CloseSessionStreams,
	})
	return service.ResetOwnerPassword(ctx, username, string(password))
}

func requestLocalOwnerReset(ctx context.Context, state string, input httpapi.LocalOwnerResetInput) (identity.OwnerPasswordResetResult, error) {
	var result identity.OwnerPasswordResetResult
	configured := plainBootstrap("BONNYREAD_LOCAL_ENDPOINT")
	if configured == "" || runtime.GOOS == "windows" {
		return result, errors.New("SQLite is held by the running core. Run with a Unix BONNYREAD_LOCAL_ENDPOINT configured on the core and CLI, or stop the core before resetting")
	}
	path, err := localSocketPath(configured, state)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return result, fmt.Errorf("connect to the local endpoint: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	data, err := json.Marshal(input)
	if err != nil {
		return result, errors.New("could not encode the local reset request")
	}
	defer clear(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local"+httpapi.LocalOwnerResetPath, bytes.NewReader(data))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := req.Write(conn); err != nil {
		return result, fmt.Errorf("send the local reset request: %w", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		// The peer may reject the request before it reads a body. Never print
		// a protocol error that could quote data received from the endpoint.
		return result, errors.New("could not read the local reset response")
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var refusal httpapi.Problem
		if decoder.Decode(&refusal) != nil || refusal.Detail == "" {
			return result, fmt.Errorf("local password reset failed (HTTP %d)", resp.StatusCode)
		}
		return result, errors.New(refusal.Detail)
	}
	if err := decoder.Decode(&result); err != nil || result.Username == "" {
		return result, errors.New("the local endpoint returned an invalid reset result")
	}
	return result, nil
}
