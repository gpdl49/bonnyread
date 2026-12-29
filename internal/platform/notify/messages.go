package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

// Chat, push and Kavita drivers (PLT-079). Each renders the event with the
// target's template (PLT-154) and posts it to the service's API. Responses are
// never stored: a 2xx is success and anything else is retried under the
// target backoff (PLT-078), as for webhooks.

// MessageDrivers lists the drivers that accept message settings.
var MessageDrivers = []notificationtarget.Impl{
	notificationtarget.ImplDiscord, notificationtarget.ImplSlack, notificationtarget.ImplTelegram,
	notificationtarget.ImplNtfy, notificationtarget.ImplGotify, notificationtarget.ImplPushover,
	notificationtarget.ImplApprise, notificationtarget.ImplKavita,
	notificationtarget.ImplPlex, notificationtarget.ImplJellyfin, notificationtarget.ImplEmby, notificationtarget.ImplKodi,
}

// IsMessageDriver reports whether impl is one of MessageDrivers.
func IsMessageDriver(impl notificationtarget.Impl) bool { return slices.Contains(MessageDrivers, impl) }

// Templated reports whether a driver renders message templates, so that it
// accepts per-event overrides.
func Templated(impl notificationtarget.Impl) bool {
	return impl == notificationtarget.ImplEmail || (IsMessageDriver(impl) && impl != notificationtarget.ImplKavita && !IsRefreshDriver(impl))
}

// DefaultMessageURL is the public API used when a target has no URL. Only
// Telegram and Pushover have one; the URL can point at a self-hosted Bot API
// server or a test fixture instead.
func DefaultMessageURL(impl notificationtarget.Impl) string {
	switch impl {
	case notificationtarget.ImplTelegram:
		return "https://api.telegram.org"
	case notificationtarget.ImplPushover:
		return "https://api.pushover.net"
	}
	return ""
}

type messageRule struct {
	url              string // "required", "optional" or "" (none)
	token            string
	recipient        string
	minimum, maximum int // priority range; equal values mean no priority
	tags             bool
}

var messageRules = map[notificationtarget.Impl]messageRule{
	notificationtarget.ImplDiscord:  {url: "required"},
	notificationtarget.ImplSlack:    {url: "required"},
	notificationtarget.ImplTelegram: {url: "optional", token: "required", recipient: "required"},
	notificationtarget.ImplNtfy:     {url: "required", token: "optional", recipient: "required", minimum: 1, maximum: 5, tags: true},
	notificationtarget.ImplGotify:   {url: "required", token: "required", minimum: 0, maximum: 10},
	// Pushover emergency priority (2) needs retry and expiry settings.
	notificationtarget.ImplPushover: {url: "optional", token: "required", recipient: "required", minimum: -2, maximum: 1},
	notificationtarget.ImplApprise:  {url: "required", tags: true},
	notificationtarget.ImplKavita:   {url: "required", token: "required"},
	// Media-server refresh (IMP-078): Plex token, Jellyfin or Emby API key,
	// or an optional Kodi "user:password".
	notificationtarget.ImplPlex:     {url: "required", token: "required"},
	notificationtarget.ImplJellyfin: {url: "required", token: "required"},
	notificationtarget.ImplEmby:     {url: "required", token: "required"},
	notificationtarget.ImplKodi:     {url: "required", token: "optional"},
}

var (
	telegramChat = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$`)
	ntfyTopic    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	pushoverKey  = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	messageTag   = regexp.MustCompile(`^[A-Za-z0-9_.:+-]{1,64}$`)
)

// ValidateMessage checks the settings of a message driver. Messages are
// user-facing and never include the token or recipient.
func ValidateMessage(impl notificationtarget.Impl, urls []string, token, recipient string, message contract.Message) error {
	rule, ok := messageRules[impl]
	if !ok {
		return errors.New("Choose a supported notification driver.")
	}
	switch {
	case rule.url == "required" && len(urls) != 1:
		return errors.New("Enter one URL for this connection.")
	case rule.url == "optional" && len(urls) > 1:
		return errors.New("Enter at most one API URL for this connection.")
	case rule.token == "required" && token == "":
		return errors.New("Enter the access token for this connection.")
	case rule.token == "" && token != "":
		return errors.New("This connection type does not use an access token.")
	case rule.recipient == "required" && recipient == "":
		return errors.New("Enter the recipient for this connection.")
	case rule.recipient == "" && recipient != "":
		return errors.New("This connection type does not use a recipient.")
	case strings.ContainsAny(token, " \t\r\n") || len(token) > 1024:
		return errors.New("Enter an access token without spaces or line breaks.")
	}
	switch impl {
	case notificationtarget.ImplTelegram:
		if !telegramChat.MatchString(recipient) {
			return errors.New("Enter a numeric Telegram chat ID or an @channel username.")
		}
		if strings.ContainsAny(token, "/?#%") {
			return errors.New("Enter a valid Telegram bot token.")
		}
	case notificationtarget.ImplNtfy:
		if !ntfyTopic.MatchString(recipient) {
			return errors.New("Enter an ntfy topic of up to 64 letters, digits, hyphens or underscores.")
		}
	case notificationtarget.ImplPushover:
		if !pushoverKey.MatchString(recipient) || !pushoverKey.MatchString(token) {
			return errors.New("Enter the 30-character Pushover user or group key and application token.")
		}
	}
	if message.Priority != nil && (rule.minimum == rule.maximum || *message.Priority < rule.minimum || *message.Priority > rule.maximum) {
		if rule.minimum == rule.maximum {
			return errors.New("This connection type does not use a priority.")
		}
		return errors.New("Enter a priority within the range this service accepts.")
	}
	if len(message.Tags) != 0 && !rule.tags {
		return errors.New("This connection type does not use tags.")
	}
	if len(message.Tags) > 10 {
		return errors.New("Enter at most 10 tags.")
	}
	for _, tag := range message.Tags {
		if !messageTag.MatchString(tag) {
			return errors.New("Use tags of letters, digits and . _ : + - only.")
		}
	}
	return ValidatePathMappings(impl, message.PathMappings)
}

// truncate shortens text to at most limit runes, marking the cut.
func truncate(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit-1]) + "…"
}

func joined(subject, text string) string {
	if subject == "" {
		return text
	}
	if text == "" {
		return subject
	}
	return subject + "\n\n" + text
}

// slackEscape escapes the control characters of Slack message formatting, so
// that event text cannot add mentions such as <!channel>.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func appriseType(event contract.Envelope) string {
	switch event.Type {
	case contract.HealthFailed:
		return "warning"
	case contract.HealthRestored:
		return "success"
	}
	return "info"
}

func (s *Service) sendMessage(ctx context.Context, target *ent.NotificationTarget, event contract.Envelope) (outcome, error) {
	urls := target.Urls
	if len(urls) == 0 && DefaultMessageURL(target.Impl) != "" {
		urls = []string{DefaultMessageURL(target.Impl)}
	}
	if ValidateMessage(target.Impl, target.Urls, target.AccessToken, target.Recipient, target.Message) != nil || len(urls) != 1 {
		return outcome{status: notificationdelivery.StatusFailed, failure: "message_settings_invalid"}, nil
	}
	base := urls[0]
	if target.Impl == notificationtarget.ImplKavita {
		return s.scanKavita(ctx, target, base)
	}
	rendered, err := Render(TemplateFor(target.Templates, event.Type), event)
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "template_render_failed"}, nil
	}
	subject, text := rendered.Subject, strings.TrimSpace(rendered.Text)
	headers := http.Header{}
	var endpoint string
	var body any
	switch target.Impl {
	case notificationtarget.ImplDiscord:
		endpoint = base
		body = map[string]any{
			"embeds": []map[string]string{{"title": truncate(subject, 256), "description": truncate(text, 4096)}},
			// Event text must not ping @everyone, roles or users.
			"allowed_mentions": map[string]any{"parse": []string{}},
		}
	case notificationtarget.ImplSlack:
		endpoint = base
		body = map[string]any{"text": truncate(slackEscape.Replace(joined(subject, text)), 39000)}
	case notificationtarget.ImplTelegram:
		endpoint, err = url.JoinPath(base, "bot"+target.AccessToken, "sendMessage")
		body = map[string]any{"chat_id": target.Recipient, "text": truncate(joined(subject, text), 4096), "disable_web_page_preview": true}
	case notificationtarget.ImplNtfy:
		endpoint = base
		message := map[string]any{"topic": target.Recipient, "title": truncate(subject, 256), "message": truncate(text, 4000)}
		if target.Message.Priority != nil {
			message["priority"] = *target.Message.Priority
		}
		if len(target.Message.Tags) != 0 {
			message["tags"] = target.Message.Tags
		}
		if target.AccessToken != "" {
			headers.Set("Authorization", "Bearer "+target.AccessToken)
		}
		body = message
	case notificationtarget.ImplGotify:
		endpoint, err = url.JoinPath(base, "message")
		message := map[string]any{"title": subject, "message": text}
		if target.Message.Priority != nil {
			message["priority"] = *target.Message.Priority
		}
		headers.Set("X-Gotify-Key", target.AccessToken)
		body = message
	case notificationtarget.ImplPushover:
		endpoint, err = url.JoinPath(base, "1", "messages.json")
		message := map[string]any{"token": target.AccessToken, "user": target.Recipient,
			"title": truncate(subject, 250), "message": truncate(text, 1024)}
		if target.Message.Priority != nil {
			message["priority"] = *target.Message.Priority
		}
		body = message
	case notificationtarget.ImplApprise:
		endpoint = base
		message := map[string]any{"title": subject, "body": text, "type": appriseType(event)}
		if len(target.Message.Tags) != 0 {
			message["tag"] = strings.Join(target.Message.Tags, ",") // any of the tags
		}
		body = message
	}
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return outcome{}, err
	}
	result, _, err := s.call(ctx, target.ProxyID, httpCall{method: http.MethodPost, endpoint: endpoint, body: payload, headers: headers})
	return result, err
}

// scanKavita exchanges the API key for a session token and asks Kavita to
// scan all libraries. A test send runs the same scan.
func (s *Service) scanKavita(ctx context.Context, target *ent.NotificationTarget, base string) (outcome, error) {
	auth, err := url.Parse(base)
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
	}
	auth = auth.JoinPath("api", "Plugin", "authenticate")
	// Kavita's plug-in authentication takes the key as a query parameter.
	auth.RawQuery = url.Values{"apiKey": {target.AccessToken}, "pluginName": {"Bonnyread"}}.Encode()
	result, response, err := s.call(ctx, target.ProxyID, httpCall{method: http.MethodPost, endpoint: auth.String(), read: true})
	if err != nil || result.status != notificationdelivery.StatusSent {
		return result, err
	}
	var session struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(response, &session) != nil || session.Token == "" || strings.ContainsAny(session.Token, "\r\n") {
		return outcome{status: notificationdelivery.StatusRetrying, failure: "receiver_rejected", httpStatus: result.httpStatus, attempted: true}, nil
	}
	scan, err := url.JoinPath(base, "api", "Library", "scan-all")
	if err != nil {
		return outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}, nil
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+session.Token)
	result, _, err = s.call(ctx, target.ProxyID, httpCall{method: http.MethodPost, endpoint: scan, headers: headers})
	return result, err
}
