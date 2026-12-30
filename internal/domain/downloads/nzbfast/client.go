// Package nzbfast implements the native HTTP contract of NZBFast.
package nzbfast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	MovieCategory = "bonnyread-movies"
	TVCategory    = "bonnyread-tv"
	Category      = MovieCategory // Default for existing movie callers.
	maxNZB        = 8 << 20
	maxResponse   = 8 << 20
)

var (
	ErrRejected  = errors.New("NZBFast rejected the add")
	ErrUncertain = errors.New("NZBFast add outcome is unknown")
)

// ProxyResolver returns the effective proxy and its settings revision.
type ProxyResolver func(context.Context) (*httpx.Proxy, string, error)

type Client struct {
	endpoint    *url.URL
	rpcEndpoint *url.URL
	key         string
	resolve     ProxyResolver

	mu             sync.Mutex
	http           *httpx.Client
	revision       string
	orphanReceipts string
}

func New(origin, key string) (*Client, error) {
	return NewWithEgress(origin, key, nil)
}

// NewWithEgress resolves the current egress before each request and reuses
// the transport while the proxy settings revision is current.
func NewWithEgress(origin, key string, resolve ProxyResolver) (*Client, error) {
	base, err := url.Parse(origin)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || key == "" {
		return nil, errors.New("invalid NZBFast origin or credential")
	}
	return &Client{endpoint: base.JoinPath("api"), rpcEndpoint: base.JoinPath("jsonrpc"), key: key, resolve: resolve}, nil
}

func (client *Client) transport(ctx context.Context) (*httpx.Client, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	var proxy *httpx.Proxy
	var revision string
	if client.resolve != nil {
		var err error
		proxy, revision, err = client.resolve(ctx)
		if err != nil {
			return nil, err
		}
	}
	if client.http != nil && client.revision == revision {
		return client.http, nil
	}
	h, err := httpx.New(httpx.Policy{
		Purpose: "nzbfast", Class: httpx.AdminConfigured, Host: client.endpoint.Hostname(),
		Proxy: proxy, EnvironmentProxy: proxy == nil, DisableRetries: true,
		Timeout: 10 * time.Second, MaxResponseBytes: maxResponse, UserAgent: "bonnyread/0.1.0",
		DialTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if client.http != nil {
		client.http.CloseIdleConnections()
	}
	client.http, client.revision = h, revision
	return h, nil
}

type AddReceipt struct {
	ClientID string
	Held     bool
}

func validMarker(marker string) bool {
	id, err := uuid.Parse(marker)
	return err == nil && id != uuid.Nil && id.String() == marker
}

// Add sends one addfile request in the default movie category.
func (client *Client) Add(ctx context.Context, marker string, nzb []byte) (AddReceipt, error) {
	return client.AddForCategory(ctx, Category, marker, nzb)
}

func supportedCategory(category string) bool {
	return category == MovieCategory || category == TVCategory
}

// AddForCategory sends one addfile request. The workflow authorizes it only after it
// persists a new submission intent. ErrUncertain requires observation only.
func (client *Client) AddForCategory(ctx context.Context, category, marker string, nzb []byte) (AddReceipt, error) {
	if !supportedCategory(category) || !validMarker(marker) || len(nzb) == 0 || len(nzb) > maxNZB {
		return AddReceipt{}, ErrRejected
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreateFormFile("nzbfile", marker+".nzb")
	if err != nil {
		return AddReceipt{}, err
	}
	if _, err := file.Write(nzb); err != nil {
		return AddReceipt{}, err
	}
	if err := form.Close(); err != nil {
		return AddReceipt{}, err
	}
	params := url.Values{
		"mode": {"addfile"}, "nzbname": {marker}, "cat": {category},
		"priority": {"0"}, "pp": {"3"}, "script": {"None"},
	}
	var result struct {
		Status *bool     `json:"status"`
		IDs    []string  `json:"nzo_ids"`
		Held   *[]string `json:"held"`
	}
	if err := client.request(ctx, http.MethodPost, params, form.FormDataContentType(), &body, &result); err != nil {
		return AddReceipt{}, fmt.Errorf("%w: %v", ErrUncertain, err)
	}
	switch {
	case result.Status == nil:
		return AddReceipt{}, ErrUncertain
	case !*result.Status:
		return AddReceipt{}, ErrRejected
	case len(result.IDs) != 1 || result.IDs[0] == "" || result.Held == nil:
		return AddReceipt{}, ErrUncertain
	case len(*result.Held) == 1 && (*result.Held)[0] == result.IDs[0]:
		return AddReceipt{ClientID: result.IDs[0], Held: true}, nil
	case len(*result.Held) == 0:
		client.recordOrphanReceipt(category, marker, result.IDs[0])
		return AddReceipt{ClientID: result.IDs[0]}, nil
	default:
		return AddReceipt{}, ErrUncertain
	}
}

func (client *Client) request(ctx context.Context, method string, query url.Values, contentType string, body io.Reader, dst any) error {
	endpoint := *client.endpoint
	query.Set("output", "json")
	endpoint.RawQuery = query.Encode()
	return client.requestEndpoint(ctx, method, endpoint, contentType, body, dst, query.Get("mode") == "addfile", false)
}

func (client *Client) requestEndpoint(ctx context.Context, method string, endpoint url.URL, contentType string, body io.Reader, dst any, add, rpc bool) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return errors.New("could not build NZBFast request")
	}
	if rpc {
		req.SetBasicAuth("bonnyread", client.key)
	} else {
		req.Header.Set("X-Api-Key", client.key)
	}
	req.Header.Set("User-Agent", "bonnyread/0.1.0")
	req.Header.Set("Accept", "application/json")
	if add {
		req.GetBody = nil
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	h, err := client.transport(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("NZBFast egress unavailable")
	}
	response, err := h.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("NZBFast request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("NZBFast HTTP status %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse {
		return errors.New("could not read bounded NZBFast response")
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return errors.New("invalid NZBFast JSON response")
	}
	return nil
}

type Row struct {
	ID               string          `json:"nzo_id"`
	Name             string          `json:"name"`
	Filename         string          `json:"filename"`
	Status           string          `json:"status"`
	HeldFor          string          `json:"held_for"`
	Storage          *string         `json:"storage"`
	MovePending      *bool           `json:"move_pending"`
	MoveFailed       *string         `json:"move_failed"`
	MoveSplit        *string         `json:"move_split"`
	PasswordRequired *bool           `json:"password_required"`
	UnpackBlockedBy  *string         `json:"unpack_blocked_by"`
	RetryAt          json.RawMessage `json:"auto_retry_at"`
}

type snapshot struct {
	Slots   *[]Row `json:"slots"`
	Matched *int   `json:"noofslots"`
	Total   *int   `json:"noofslots_total"`
}

func (snapshot *snapshot) rows(fullQueue bool) ([]Row, error) {
	if snapshot == nil || snapshot.Slots == nil || snapshot.Matched == nil ||
		len(*snapshot.Slots) != *snapshot.Matched {
		return nil, errors.New("incomplete NZBFast observation")
	}
	if fullQueue && (snapshot.Total == nil || *snapshot.Matched != *snapshot.Total) {
		return nil, errors.New("partial NZBFast queue")
	}
	ids := make(map[string]bool, len(*snapshot.Slots))
	for i := range *snapshot.Slots {
		row := &(*snapshot.Slots)[i]
		if fullQueue && row.Filename != "" {
			if row.Name != "" && row.Name != row.Filename {
				return nil, errors.New("conflicting NZBFast queue names")
			}
			row.Name = row.Filename
		}
		if row.ID == "" || row.Name == "" || row.Status == "" || ids[row.ID] {
			return nil, errors.New("ambiguous NZBFast row identity")
		}
		ids[row.ID] = true
	}
	return *snapshot.Slots, nil
}

func (client *Client) Observe(ctx context.Context, marker, knownID string) (Observation, error) {
	if !validMarker(marker) {
		return Observation{}, errors.New("invalid download marker")
	}
	queue, err := client.queue(ctx)
	if err != nil {
		return Observation{}, err
	}
	history, err := client.markerHistory(ctx, marker, knownID)
	if err != nil {
		return Observation{}, err
	}
	return Reconcile(marker, knownID, queue, history), nil
}

func (client *Client) history(ctx context.Context, method string, params url.Values, body io.Reader) ([]Row, error) {
	var result struct {
		History *snapshot `json:"history"`
	}
	content := ""
	if body != nil {
		content = "application/json"
	}
	if err := client.request(ctx, method, params, content, body, &result); err != nil {
		return nil, err
	}
	return result.History.rows(false)
}

func retryPending(row Row) bool {
	value := strings.TrimSpace(string(row.RetryAt))
	return value != "" && value != "null"
}
