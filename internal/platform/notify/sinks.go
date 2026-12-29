package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

const httpTimeout = 10 * time.Second
const outputLimit = 64 << 10

type outcome struct {
	status     notificationdelivery.Status
	failure    string
	output     string
	httpStatus int
	gone       bool
	attempted  bool
}

func notificationPolicy(proxy *httpx.Proxy) httpx.Policy {
	return httpx.Policy{
		Purpose: "notification", UseConfiguredRequestHost: true, Class: httpx.AdminConfigured,
		Timeout: httpTimeout, MaxResponseBytes: responseLimit, DisableRetries: true,
		Proxy: proxy, EnvironmentProxy: proxy == nil, UserAgent: "Go-http-client/1.1",
	}
}

func outboundClient() *httpx.Client {
	client, err := httpx.New(notificationPolicy(nil))
	if err != nil {
		panic(err) // Constant policy with no configurable proxy.
	}
	return client
}

func (s *Service) Close() { s.client.CloseIdleConnections() }

func (s *Service) send(ctx context.Context, target *ent.NotificationTarget, id string, event contract.Envelope, test bool) (outcome, error) {
	switch target.Impl {
	case notificationtarget.ImplAlertmanager:
		return s.sendAlerts(ctx, target, test)
	case notificationtarget.ImplEmail:
		return s.sendEmail(ctx, target, id, event, test)
	case notificationtarget.ImplDiscord, notificationtarget.ImplSlack, notificationtarget.ImplTelegram,
		notificationtarget.ImplNtfy, notificationtarget.ImplGotify, notificationtarget.ImplPushover,
		notificationtarget.ImplApprise, notificationtarget.ImplKavita:
		return s.sendMessage(ctx, target, event)
	case notificationtarget.ImplPlex, notificationtarget.ImplJellyfin, notificationtarget.ImplEmby, notificationtarget.ImplKodi:
		// Deliveries go through deliverRefresh; this is the test send.
		return s.sendRefresh(ctx, target, nil, test)
	case notificationtarget.ImplScript:
		if !s.AllowScripts {
			return outcome{status: notificationdelivery.StatusSkipped, failure: "scripts_disabled"}, nil
		}
		payload, err := json.Marshal(event)
		if err != nil {
			return outcome{}, err
		}
		return s.runScript(ctx, target, event, payload)
	default:
		payload, err := json.Marshal(event)
		if err != nil {
			return outcome{}, err
		}
		headers := http.Header{}
		headers.Set("X-Bonnyread-Event", event.Type)
		headers.Set("X-Bonnyread-Delivery", id)
		if test {
			headers.Set("X-Bonnyread-Test", "true")
		}
		if target.SigningSecret != "" {
			timestamp := strconv.FormatInt(s.now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(target.SigningSecret))
			io.WriteString(mac, timestamp+".")
			mac.Write(payload)
			headers.Set("X-Bonnyread-Signature", "t="+timestamp+",v1="+hex.EncodeToString(mac.Sum(nil)))
		}
		if len(target.Urls) != 1 {
			return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
		}
		result, err := s.post(ctx, target.ProxyID, target.Urls[0], payload, headers)
		if result.httpStatus == http.StatusGone {
			result.status, result.failure, result.gone = notificationdelivery.StatusFailed, "receiver_gone", true
		}
		return result, err
	}
}

func (s *Service) post(ctx context.Context, proxyID *string, endpoint string, payload []byte, headers http.Header) (outcome, error) {
	result, _, err := s.call(ctx, proxyID, httpCall{method: http.MethodPost, endpoint: endpoint, body: payload, headers: headers})
	return result, err
}

// httpCall is one outbound request. A nil body sends no content; read returns
// the response body of a 2xx reply (at most responseLimit bytes) instead of
// discarding it.
type httpCall struct {
	method   string
	endpoint string
	body     []byte
	headers  http.Header
	read     bool
}

const responseLimit = 64 << 10

func (s *Service) call(ctx context.Context, proxyID *string, c httpCall) (outcome, []byte, error) {
	var body io.Reader
	if c.body != nil {
		body = bytes.NewReader(c.body)
	}
	request, err := http.NewRequestWithContext(ctx, c.method, c.endpoint, body)
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil, nil
	}
	if c.headers != nil {
		request.Header = c.headers.Clone()
	}
	if c.body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	proxy, _, err := settings.Proxy(ctx, s.db.Catalog, proxyID)
	if err != nil {
		return outcome{}, nil, err
	}
	client := s.client
	if proxy != nil {
		client, err = httpx.New(notificationPolicy(proxy))
		if err != nil {
			return outcome{}, nil, err
		}
		defer client.CloseIdleConnections()
	}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return outcome{}, nil, ctx.Err()
		}
		return outcome{status: notificationdelivery.StatusRetrying, failure: "receiver_unreachable", attempted: true}, nil, nil
	}
	defer response.Body.Close()
	result := outcome{httpStatus: response.StatusCode, attempted: true}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		result.status = notificationdelivery.StatusSent
	} else {
		result.status, result.failure = notificationdelivery.StatusRetrying, "receiver_rejected"
	}
	// Do not persist or log remote response text. It may reflect credentials.
	if c.read && result.status == notificationdelivery.StatusSent {
		data, err := io.ReadAll(io.LimitReader(response.Body, responseLimit))
		if err != nil {
			if ctx.Err() != nil {
				return outcome{}, nil, ctx.Err()
			}
			return outcome{status: notificationdelivery.StatusRetrying, failure: "receiver_unreachable", attempted: true}, nil, nil
		}
		return result, data, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return result, nil, nil
}

// ValidateURL accepts local and remote HTTP receivers. URL credentials, query
// strings and paths are never returned by the settings API.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\r\n\t") {
		return errors.New("Enter a valid HTTP or HTTPS receiver URL without user information or a fragment.")
	}
	return nil
}

func executable(path string) bool {
	file, err := os.Stat(path)
	return err == nil && filepath.IsAbs(path) && file.Mode().IsRegular() && file.Mode().Perm()&0111 != 0
}

type cappedOutput struct{ bytes.Buffer }

func (w *cappedOutput) Write(p []byte) (int, error) {
	_, _ = w.Buffer.Write(p[:min(len(p), outputLimit-w.Len())])
	return len(p), nil
}

func (s *Service) runScript(ctx context.Context, target *ent.NotificationTarget, event contract.Envelope, payload []byte) (outcome, error) {
	if !executable(target.ScriptPath) {
		return outcome{status: notificationdelivery.StatusRetrying, failure: "script_unavailable"}, nil
	}
	file, err := os.CreateTemp("", "bonnyread-notification-*.json")
	if err != nil {
		return outcome{}, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(payload)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return outcome{}, err
	}
	deadline, cancel := context.WithTimeout(ctx, time.Duration(target.ScriptTimeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(deadline, target.ScriptPath, target.ScriptArgs...)
	cmd.WaitDelay = time.Second
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TZ=" + os.Getenv("TZ"),
		"BONNYREAD_EVENT_TYPE=" + event.Type, "BONNYREAD_EVENT_ID=" + event.ID,
		"BONNYREAD_EVENT_FILE=" + file.Name(),
	}
	var output cappedOutput
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(payload), &output, &output
	err = cmd.Run()
	if ctx.Err() != nil {
		return outcome{}, ctx.Err()
	}
	result := outcome{status: notificationdelivery.StatusSent, attempted: true, output: strings.ToValidUTF8(output.String(), "")}
	if s.Scrub != nil {
		result.output = s.Scrub(result.output)
	}
	if len(result.output) > outputLimit {
		result.output = strings.ToValidUTF8(result.output[:outputLimit], "")
	}
	switch {
	case deadline.Err() != nil:
		result.status, result.failure = notificationdelivery.StatusRetrying, "script_timed_out"
	case err != nil:
		result.status, result.failure = notificationdelivery.StatusRetrying, "script_failed"
	}
	return result, nil
}

// TestSend records a one-shot delivery using the real sink, without changing
// backoff for automatic traffic. The caller supplies the transaction that
// records its audit trail and any idempotency response.
func (s *Service) TestSend(ctx context.Context, targetID, actor string, record func(*store.Tx, *ent.NotificationDelivery) error) (*ent.NotificationDelivery, error) {
	unlock, err := s.LockTarget(ctx, targetID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	target, err := getTarget(ctx, s.db.Catalog, targetID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	event := contract.NewEnvelope(contract.Test, s.Instance, s.testSource(target, actor), now)
	id, err := newDeliveryID()
	if err != nil {
		return nil, err
	}
	result, err := s.send(ctx, target, id, event, true)
	if err != nil {
		return nil, err
	}
	if result.status == notificationdelivery.StatusRetrying {
		result.status = notificationdelivery.StatusFailed
	}
	var row *ent.NotificationDelivery
	err = s.db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		row, err = createDelivery(ctx, tx.Catalog, target.ID, id, event, true, now)
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, target, row, result, "", now, nil); err != nil {
			return err
		}
		row, err = tx.Catalog.NotificationDelivery.Get(ctx, row.ID)
		if err != nil {
			return err
		}
		return record(tx, row)
	})
	return row, err
}
