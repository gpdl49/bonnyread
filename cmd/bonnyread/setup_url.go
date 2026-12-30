package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"time"
)

// runSetupURL prints a fresh first-Owner setup URL (API-094, API-100). It asks
// the running server over the local endpoint, which accepts only the service
// account, root or an elevated Administrator.
func runSetupURL(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: bonnyread setup-url")
	}
	if runtime.GOOS == "windows" {
		return errors.New("setup-url is not yet supported on Windows; use the desktop app's local pairing")
	}
	path := plainBootstrap("BONNYREAD_LOCAL_ENDPOINT")
	path, err := localSocketPath(path, stateDirectory())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("connect to the local endpoint %s (is the server running with BONNYREAD_LOCAL_ENDPOINT set?): %w", path, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	return requestSetupURL(conn, out)
}

func localSocketPath(path, stateDir string) (string, error) {
	if path != "" && path != "default" {
		return path, nil
	}
	state, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return "", fmt.Errorf("resolve state directory: %w", err)
	}
	return filepath.Join(state, "run", "bonnyread.sock"), nil
}

func requestSetupURL(conn io.ReadWriter, out io.Writer) error {
	req, err := http.NewRequest(http.MethodPost, "http://local/api/v1/local/setup-url", http.NoBody)
	if err != nil {
		return err
	}
	if err := req.Write(conn); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var problem struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(data, &problem)
		return fmt.Errorf("setup URL unavailable: %s (%s)", problem.Detail, problem.Code)
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &body); err != nil || body.URL == "" {
		return errors.New("the server returned no setup URL")
	}
	_, err = fmt.Fprintln(out, body.URL)
	return err
}
