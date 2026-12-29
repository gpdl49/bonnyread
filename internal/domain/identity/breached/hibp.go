package breached

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

// HIBPBaseURL is the Pwned Passwords range API.
const HIBPBaseURL = "https://api.pwnedpasswords.com"

// ErrOnline reports a failed online check. Its message never contains the
// password, its hash or the hash prefix.
var ErrOnline = errors.New("online breached-password check failed")

// HIBPPolicy is the outbound policy for the range API. The destination is a
// fixed public host chosen by code, so the default egress proxy applies.
// Retries are off: a password change waits for at most one request.
func HIBPPolicy(proxy *httpx.Proxy) httpx.Policy {
	return httpx.Policy{
		Purpose: "breached_password", Host: "api.pwnedpasswords.com", Class: httpx.AdminConfigured,
		Timeout: 5 * time.Second, MaxResponseBytes: 1 << 20, DisableRetries: true,
		Proxy: proxy, EnvironmentProxy: proxy == nil,
	}
}

// HIBP queries the k-anonymity range API. Only the first five hexadecimal
// characters of the password's SHA-1 leave the process.
type HIBP struct {
	Client  *httpx.Client
	BaseURL string // HIBPBaseURL when empty
}

// Breached reports whether the range for password's SHA-1 prefix lists the
// remaining suffix with a non-zero count. Padding entries (count 0) are
// ignored.
func (h HIBP) Breached(ctx context.Context, password string) (bool, error) {
	sum := sha1.Sum([]byte(password))
	digest := strings.ToUpper(hex.EncodeToString(sum[:]))
	prefix, suffix := digest[:5], digest[5:]
	base := h.BaseURL
	if base == "" {
		base = HIBPBaseURL
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/range/"+prefix, nil)
	if err != nil {
		return false, fmt.Errorf("%w: invalid endpoint", ErrOnline)
	}
	request.Header.Set("Add-Padding", "true")
	response, err := h.Client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return false, fmt.Errorf("%w: %w", ErrOnline, ctx.Err())
		}
		return false, fmt.Errorf("%w: request failed", ErrOnline)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("%w: HTTP %d", ErrOnline, response.StatusCode)
	}
	found := false
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		hash, count, ok := strings.Cut(line, ":")
		if !ok || len(hash) != len(suffix) {
			return false, fmt.Errorf("%w: malformed response", ErrOnline)
		}
		n, err := strconv.ParseUint(count, 10, 64)
		if err != nil {
			return false, fmt.Errorf("%w: malformed response", ErrOnline)
		}
		if n > 0 && strings.EqualFold(hash, suffix) {
			found = true
		}
	}
	if scanner.Err() != nil {
		return false, fmt.Errorf("%w: response could not be read", ErrOnline)
	}
	return found, nil
}
