// Package settingspreview reads Radarr and Sonarr settings through an
// allowlist of GET endpoints and returns a sanitized, read-only preview.
//
// The preview never writes to the source. Values are taken only from typed
// fields with explicit sanitizers; connection credentials are never copied and
// are reported as references that require re-entry.
package settingspreview

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// Pinned upstream versions represented by testdata/settings-preview.
const (
	RadarrVersion = "6.4.4.10684"
	SonarrVersion = "4.0.13.2931"
)

const (
	maxResponse = 4 << 20
	maxKey      = 256
	userAgent   = "bonnyread-settings-preview"
)

var (
	ErrAuth               = errors.New("settings source rejected the credential")
	ErrUnsupportedVersion = errors.New("settings source version is not supported")
	ErrUnavailable        = errors.New("settings source is unavailable")
	errInvalidSource      = errors.New("invalid settings source")
)

// Upstream endpoints. Both pinned versions serve the v3 API.
const (
	epStatus     = "/api/v3/system/status"
	epRootFolder = "/api/v3/rootfolder"
	epNaming     = "/api/v3/config/naming"
	epMedia      = "/api/v3/config/mediamanagement"
	epQuality    = "/api/v3/qualityprofile"
	epDelay      = "/api/v3/delayprofile"
	epIndexer    = "/api/v3/indexer"
	epDownload   = "/api/v3/downloadclient"
)

// endpoints is the complete GET allowlist, in request order.
var endpoints = []string{epStatus, epRootFolder, epNaming, epMedia, epQuality, epDelay, epIndexer, epDownload}

type Client struct {
	origin *url.URL
	key    string
	http   *http.Client
}

// New accepts an exact origin (scheme and host, optional port, no path,
// credentials, query or fragment) and the source API key.
func New(origin, key string) (*Client, error) {
	base, err := url.Parse(origin)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.Opaque != "" || base.User != nil || base.RawQuery != "" || base.ForceQuery ||
		base.Fragment != "" || (base.Path != "" && base.Path != "/") || base.RawPath != "" ||
		strings.ContainsAny(origin, "@#") || strings.HasSuffix(base.Host, ":") || !validKey(key) {
		return nil, errors.New("invalid settings source origin or credential")
	}
	if port := base.Port(); port != "" && !validPort(port) {
		return nil, errors.New("invalid settings source origin or credential")
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &Client{
		origin: &url.URL{Scheme: base.Scheme, Host: base.Host},
		key:    key,
		http: &http.Client{
			Transport: transport,
			Timeout:   15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func validKey(key string) bool {
	if key == "" || len(key) > maxKey {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] <= ' ' || key[i] > '~' {
			return false
		}
	}
	return true
}

func validPort(port string) bool {
	if len(port) > 5 {
		return false
	}
	n := 0
	for _, r := range port {
		if r < '0' || r > '9' {
			return false
		}
		n = n*10 + int(r-'0')
	}
	return n >= 1 && n <= 65535
}

type fetchFailure int

const (
	failNone fetchFailure = iota
	failAuth
	failUnavailable
	failInvalid
)

// fetch performs one allowlisted GET. Errors never carry upstream bodies,
// URLs or headers.
func (client *Client) fetch(ctx context.Context, path string, dst any) (fetchFailure, error) {
	endpoint := *client.origin
	endpoint.Path = path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return failUnavailable, nil
	}
	req.Header.Set("X-Api-Key", client.key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	response, err := client.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return failNone, ctx.Err()
		}
		return failUnavailable, nil
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return failAuth, nil
	case response.StatusCode != http.StatusOK:
		return failUnavailable, nil
	}
	if media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type")); err != nil || media != "application/json" {
		return failInvalid, nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		if ctx.Err() != nil {
			return failNone, ctx.Err()
		}
		return failUnavailable, nil
	}
	if len(data) > maxResponse || json.Unmarshal(data, dst) != nil {
		return failInvalid, nil
	}
	return failNone, nil
}

type sourceSpec struct {
	app     string
	version string
	movies  bool
}

func specFor(source gen.SettingsSource) (sourceSpec, bool) {
	switch source {
	case gen.Radarr:
		return sourceSpec{app: "Radarr", version: RadarrVersion, movies: true}, true
	case gen.Sonarr:
		return sourceSpec{app: "Sonarr", version: SonarrVersion}, true
	}
	return sourceSpec{}, false
}

// Preview verifies the source identity and pinned version, then reads each
// allowlisted endpoint. Status-endpoint authentication, availability and
// version failures fail closed; any later endpoint failure, including
// 401/403, is reported as a per-endpoint issue.
func (client *Client) Preview(ctx context.Context, source gen.SettingsSource) (gen.SettingsPreview, error) {
	return client.preview(ctx, source, nil)
}

func (client *Client) preview(ctx context.Context, source gen.SettingsSource, naming *RadarrNaming) (gen.SettingsPreview, error) {
	spec, ok := specFor(source)
	if !ok {
		return gen.SettingsPreview{}, errInvalidSource
	}
	var status struct {
		AppName *string `json:"appName"`
		Version *string `json:"version"`
	}
	failure, err := client.fetch(ctx, epStatus, &status)
	if err != nil {
		return gen.SettingsPreview{}, err
	}
	switch failure {
	case failAuth:
		return gen.SettingsPreview{}, ErrAuth
	case failUnavailable, failInvalid:
		return gen.SettingsPreview{}, ErrUnavailable
	}
	if status.AppName == nil || status.Version == nil || *status.AppName != spec.app || *status.Version != spec.version {
		return gen.SettingsPreview{}, ErrUnsupportedVersion
	}
	b := newBuilder(client.key)
	for _, step := range []struct {
		endpoint string
		read     func(*builder, sourceSpec, json.RawMessage) bool
	}{
		{epRootFolder, readRootFolders},
		{epNaming, readNaming},
		{epMedia, readMediaManagement},
		{epQuality, readQualityProfiles},
		{epDelay, readDelayProfiles},
		{epIndexer, readIndexers},
		{epDownload, readDownloadClients},
	} {
		var raw json.RawMessage
		failure, err := client.fetch(ctx, step.endpoint, &raw)
		if errors.Is(err, context.DeadlineExceeded) {
			b.issue(step.endpoint, IssueUnavailable)
			continue
		}
		if err != nil {
			return gen.SettingsPreview{}, err
		}
		switch failure {
		case failAuth:
			// The status check already proved the credential; a later 401/403
			// is endpoint-scoped (for example a permission change mid-read).
			b.issue(step.endpoint, IssueUpstreamAuthFailed)
			continue
		case failUnavailable:
			b.issue(step.endpoint, IssueUnavailable)
			continue
		case failInvalid:
			b.issue(step.endpoint, IssueInvalidResponse)
			continue
		}
		if naming != nil && step.endpoint == epNaming {
			naming.read(b, raw)
		}
		mark := len(b.fields)
		if !step.read(b, spec, raw) {
			b.fields = b.fields[:mark]
			b.issue(step.endpoint, IssueInvalidResponse)
		}
	}
	if naming != nil {
		naming.finish(b, client.origin.Hostname(), spec.version)
	}
	return b.finish(source, spec.version), nil
}
