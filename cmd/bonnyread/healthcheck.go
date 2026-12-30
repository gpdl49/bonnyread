package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// runHealthcheck is the container health check (DEP-012, DEP-043): it calls
// /livez on the main listener and succeeds only on a 2xx status (204 today). The image has no
// shell, so HEALTHCHECK runs this subcommand.
func runHealthcheck(ctx context.Context, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: bonnyread healthcheck")
	}
	listen, err := readBootstrap("BONNYREAD_HTTP_ADDR", os.LookupEnv)
	if err != nil {
		return err
	}
	target, err := livezURL(listen.value)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("health check failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("health check failed: /livez returned %d", response.StatusCode)
	}
	return nil
}

// livezURL maps the listen address to a loopback URL: a wildcard or empty
// host is reached through 127.0.0.1 (or ::1 for an IPv6 wildcard).
func livezURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return "", fmt.Errorf("cannot derive the health check address from %q", listen)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/livez", nil
}
