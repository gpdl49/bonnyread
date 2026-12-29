package notify

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationsubscription"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

type TargetUpdate struct {
	Name                 *string
	Enabled              *bool
	Urls                 *[]string
	SigningSecret        *string
	ScriptPath           *string
	ScriptArguments      *[]string
	ScriptTimeoutSeconds *int
	MinimumSeverity      *notificationtarget.MinSeverity
	Email                *EmailSettings
	Message              *MessageSettings
	Subscriptions        *[]Subscription
	Templates            *[]contract.Template
}

type Subscription struct {
	EventPattern string
	Filter       contract.Filter
}

type EmailSettings struct {
	Host, Security, From        string
	To                          []string
	Port                        *int
	ReplyTo, Username, Password *string
}

type MessageSettings struct {
	AccessToken, Recipient *string
	Priority               **int
	Tags                   *[]string
	PathMappings           *[]contract.PathMapping
}

type SettingsError struct {
	Detail    string
	Templates []IndexedTemplateError
}

func (err SettingsError) Error() string { return err.Detail }

type IndexedTemplateError struct {
	Index int
	TemplateError
}

func valueOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}

func TargetQuery(catalog *ent.Client) *ent.NotificationTargetQuery {
	return catalog.NotificationTarget.Query().WithSubscriptions(func(query *ent.NotificationSubscriptionQuery) {
		query.Order(ent.Asc(notificationsubscription.FieldID))
	})
}

func ReadTarget(ctx context.Context, catalog *ent.Client, id string) (*ent.NotificationTarget, error) {
	return TargetQuery(catalog).Where(notificationtarget.ID(id)).Only(ctx)
}

func (service *Service) NewTarget(ctx context.Context, tx *store.Tx, driver notificationtarget.Impl, owner string, fields TargetUpdate, staged bool, mapOwnerError func(error) error) (*ent.NotificationTarget, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	row := &ent.NotificationTarget{ID: id.String(), Impl: driver, OwnerUserID: owner,
		Enabled: true, Version: 1, ScriptTimeout: 60, MinSeverity: notificationtarget.MinSeverityWarning}
	if owner != "" {
		if _, err := tx.Catalog.User.Get(ctx, owner); err != nil {
			return nil, mapOwnerError(err)
		}
	}
	if driver == notificationtarget.ImplScript && !service.AllowScripts {
		return nil, SettingsError{Detail: "Script notification connections are disabled on this server."}
	}
	if driver == notificationtarget.ImplWebhook && fields.SigningSecret == nil {
		var secret [32]byte
		rand.Read(secret[:])
		row.SigningSecret = base64.RawURLEncoding.EncodeToString(secret[:])
	}
	if err := service.ApplyTargetSettings(row, fields, staged); err != nil {
		return nil, err
	}
	if err := insertTarget(ctx, tx, row, fields); err != nil {
		return nil, err
	}
	return row, nil
}

func insertTarget(ctx context.Context, tx *store.Tx, row *ent.NotificationTarget, fields TargetUpdate) error {
	if err := tx.Catalog.NotificationTarget.Create().SetID(row.ID).SetImpl(row.Impl).
		SetOwnerUserID(row.OwnerUserID).SetName(row.Name).SetEnabled(row.Enabled).SetUrls(row.Urls).
		SetSigningSecret(row.SigningSecret).SetScriptPath(row.ScriptPath).SetScriptArgs(row.ScriptArgs).
		SetScriptTimeout(row.ScriptTimeout).SetMinSeverity(row.MinSeverity).SetEmail(row.Email).
		SetSMTPUsername(row.SMTPUsername).SetSMTPPassword(row.SMTPPassword).SetTemplates(row.Templates).
		SetAccessToken(row.AccessToken).SetRecipient(row.Recipient).SetMessage(row.Message).Exec(ctx); err != nil {
		return err
	}
	if err := replaceSubscriptions(ctx, tx, row.ID, fields.Subscriptions); err != nil {
		return err
	}
	return nil
}

func (service *Service) UpdateTarget(ctx context.Context, tx *store.Tx, row *ent.NotificationTarget, fields TargetUpdate, staged bool) error {
	if err := service.ApplyTargetSettings(row, fields, staged); err != nil {
		return err
	}
	if err := tx.Catalog.NotificationTarget.UpdateOneID(row.ID).
		SetName(row.Name).SetUrls(row.Urls).SetSigningSecret(row.SigningSecret).SetEnabled(row.Enabled).
		SetScriptPath(row.ScriptPath).SetScriptArgs(row.ScriptArgs).SetScriptTimeout(row.ScriptTimeout).
		SetMinSeverity(row.MinSeverity).SetEmail(row.Email).SetSMTPUsername(row.SMTPUsername).SetSMTPPassword(row.SMTPPassword).
		SetTemplates(row.Templates).SetAccessToken(row.AccessToken).SetRecipient(row.Recipient).SetMessage(row.Message).
		AddVersion(1).SetFailures(0).ClearDisabledUntil().SetLastError("").Exec(ctx); err != nil {
		return err
	}
	if err := replaceSubscriptions(ctx, tx, row.ID, fields.Subscriptions); err != nil {
		return err
	}
	if err := service.ClearIssue(ctx, tx, row.ID); err != nil {
		return err
	}
	return nil
}

func (service *Service) DeleteTarget(ctx context.Context, tx *store.Tx, id string) error {
	if err := tx.Catalog.NotificationTarget.DeleteOneID(id).Exec(ctx); err != nil {
		return err
	}
	return service.ClearIssue(ctx, tx, id)
}

func PublishTargetChange(ctx context.Context, tx *store.Tx, id, change string) error {
	return tx.Publish(ctx, "notifications", "notification.changed", map[string]string{"id": id, "action": change})
}

func (service *Service) ApplyTargetSettings(row *ent.NotificationTarget, fields TargetUpdate, stagedTemplates bool) error {
	row.Name = strings.TrimSpace(valueOr(fields.Name, row.Name))
	row.Enabled = valueOr(fields.Enabled, row.Enabled)
	row.Urls = valueOr(fields.Urls, row.Urls)
	row.ScriptPath = valueOr(fields.ScriptPath, row.ScriptPath)
	row.ScriptArgs = valueOr(fields.ScriptArguments, row.ScriptArgs)
	row.ScriptTimeout = valueOr(fields.ScriptTimeoutSeconds, row.ScriptTimeout)
	row.MinSeverity = valueOr(fields.MinimumSeverity, row.MinSeverity)
	if fields.SigningSecret != nil {
		row.SigningSecret = *fields.SigningSecret
	}
	if row.Urls == nil {
		row.Urls = []string{}
	}
	if row.ScriptArgs == nil {
		row.ScriptArgs = []string{}
	}
	if fields.Email != nil {
		applyEmailSettings(row, *fields.Email)
	}
	if fields.Message != nil {
		applyMessageSettings(row, *fields.Message)
	}
	if err := service.validateTargetSettings(row, fields, stagedTemplates); err != nil {
		return err
	}
	if fields.Templates != nil {
		templates := make([]contract.Template, 0, len(*fields.Templates))
		// Preserve staged overrides when a shipped server edits the published settings.
		if !stagedTemplates {
			for _, t := range row.Templates {
				if TemplateTypeAvailable(t.EventType, true) && !TemplateTypeAvailable(t.EventType, false) {
					templates = append(templates, t)
				}
			}
		}
		for _, t := range *fields.Templates {
			templates = append(templates, t)
		}
		row.Templates = templates
	}
	return nil
}

var patternSyntax = regexp.MustCompile(`^(\*|[a-z][a-z_0-9]*(\.[a-z][a-z_0-9]*)*(\.[a-z][a-z_0-9]*|\.\*))$`)

func (service *Service) validateTargetSettings(row *ent.NotificationTarget, fields TargetUpdate, stagedTemplates bool) error {
	invalid := func(detail string) error { return SettingsError{Detail: detail} }
	if row.Name == "" {
		return invalid("Enter a notification connection name.")
	}
	hasScriptFields := fields.ScriptPath != nil || fields.ScriptArguments != nil || fields.ScriptTimeoutSeconds != nil
	if row.Impl != notificationtarget.ImplEmail && fields.Email != nil {
		return invalid("Only email connections accept SMTP settings.")
	}
	if !Templated(row.Impl) && fields.Templates != nil {
		return invalid("Only email and message connections accept templates.")
	}
	if !IsMessageDriver(row.Impl) && fields.Message != nil {
		return invalid("Only message connections accept message settings.")
	}
	switch row.Impl {
	case notificationtarget.ImplWebhook:
		if len(row.Urls) != 1 || hasScriptFields || fields.MinimumSeverity != nil {
			return invalid("Webhooks need one URL and accept signing and subscription settings.")
		}
	case notificationtarget.ImplAlertmanager:
		if len(row.Urls) == 0 || len(row.Urls) > 8 || hasScriptFields || fields.SigningSecret != nil ||
			row.OwnerUserID != "" || len(valueOr(fields.Subscriptions, nil)) != 0 {
			return invalid("Alertmanager uses system connections with URLs and a minimum severity.")
		}
	case notificationtarget.ImplEmail:
		if len(row.Urls) != 0 || hasScriptFields || fields.SigningSecret != nil || fields.MinimumSeverity != nil {
			return invalid("Email connections need SMTP settings, recipients and subscriptions.")
		}
		if err := ValidateEmail(row.Email); err != nil {
			return invalid(err.Error())
		}
		if err := ValidateTemplates(valueOr(fields.Templates, nil), stagedTemplates); err != nil {
			return err
		}
	case notificationtarget.ImplScript:
		if !service.AllowScripts && row.Enabled {
			return invalid("Script notification connections are disabled on this server.")
		}
		if !filepath.IsAbs(row.ScriptPath) || strings.ContainsRune(row.ScriptPath, 0) || row.ScriptTimeout < 1 ||
			row.ScriptTimeout > 60 || fields.Urls != nil || fields.SigningSecret != nil || fields.MinimumSeverity != nil ||
			slices.ContainsFunc(row.ScriptArgs, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
			return invalid("Scripts need an absolute executable path, arguments and a timeout up to 60 seconds.")
		}
	case notificationtarget.ImplDiscord, notificationtarget.ImplSlack, notificationtarget.ImplTelegram,
		notificationtarget.ImplNtfy, notificationtarget.ImplGotify, notificationtarget.ImplPushover,
		notificationtarget.ImplApprise, notificationtarget.ImplKavita,
		notificationtarget.ImplPlex, notificationtarget.ImplJellyfin, notificationtarget.ImplEmby, notificationtarget.ImplKodi:
		if hasScriptFields || fields.SigningSecret != nil || fields.MinimumSeverity != nil {
			return invalid("Message connections accept a URL, message settings, templates and subscriptions.")
		}
		if err := ValidateMessage(row.Impl, row.Urls, row.AccessToken, row.Recipient, row.Message); err != nil {
			return invalid(err.Error())
		}
		if err := ValidateTemplates(valueOr(fields.Templates, nil), stagedTemplates); err != nil {
			return err
		}
	default:
		return invalid("Choose a supported notification driver.")
	}
	for _, endpoint := range row.Urls {
		if err := ValidateURL(endpoint); err != nil {
			return invalid(err.Error())
		}
	}
	if row.SigningSecret != "" && len(row.SigningSecret) < 32 {
		return invalid("Use a webhook signing secret of at least 32 bytes.")
	}
	for _, sub := range valueOr(fields.Subscriptions, nil) {
		if !patternSyntax.MatchString(sub.EventPattern) {
			return invalid("Use a dotted event ID or wildcard pattern.")
		}
		filter := sub.Filter
		if filter.OwnOnly && row.OwnerUserID == "" {
			return invalid("An own-only subscription requires a connection owner.")
		}
	}
	return nil
}

func replaceSubscriptions(ctx context.Context, tx *store.Tx, id string, fields *[]Subscription) error {
	if fields == nil {
		return nil
	}
	if _, err := tx.Catalog.NotificationSubscription.Delete().Where(notificationsubscription.TargetID(id)).Exec(ctx); err != nil {
		return err
	}
	for _, sub := range *fields {
		if err := tx.Catalog.NotificationSubscription.Create().SetTargetID(id).SetEventPattern(sub.EventPattern).
			SetFilter(sub.Filter).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func RegisterTargetSecrets(row *ent.NotificationTarget) {
	metrics.Secrets.Add(row.SigningSecret)
	metrics.Secrets.Add(row.Urls...)
	metrics.Secrets.Add(row.ScriptArgs...)
	metrics.Secrets.Add(row.SMTPUsername, row.SMTPPassword)
	metrics.Secrets.Add(row.AccessToken, row.Recipient)
}

func applyMessageSettings(row *ent.NotificationTarget, input MessageSettings) {
	// The token and recipient are write-only: omitted keeps, null clears, a
	// value replaces. Priority follows the same rule; tags are replaced when sent.
	if input.AccessToken != nil {
		row.AccessToken = *input.AccessToken
	}
	if input.Recipient != nil {
		row.Recipient = *input.Recipient
		row.Recipient = strings.TrimSpace(row.Recipient)
	}
	if input.Priority != nil {
		row.Message.Priority = *input.Priority
	}
	if input.Tags != nil {
		row.Message.Tags = slices.Clone(*input.Tags)
	}
	if input.PathMappings != nil {
		row.Message.PathMappings = nil
		for _, m := range *input.PathMappings {
			row.Message.PathMappings = append(row.Message.PathMappings, contract.PathMapping{From: strings.TrimSpace(m.From), To: strings.TrimSpace(m.To)})
		}
	}
}

func applyEmailSettings(row *ent.NotificationTarget, input EmailSettings) {
	security := string(input.Security)
	to := make([]string, 0, len(input.To))
	for _, address := range input.To {
		to = append(to, strings.TrimSpace(address))
	}
	row.Email = contract.Email{
		Host: strings.TrimSpace(input.Host), Port: valueOr(input.Port, DefaultSMTPPort(security)), Security: security,
		From: strings.TrimSpace(input.From), To: to, ReplyTo: strings.TrimSpace(valueOr(input.ReplyTo, "")),
	}
	// Credentials are write-only: omitted keeps, null clears, a value replaces.
	if input.Username != nil {
		row.SMTPUsername = *input.Username
	}
	if input.Password != nil {
		row.SMTPPassword = *input.Password
	}
}

func ValidateTemplates(templates []contract.Template, staged bool) error {
	if len(templates) == 0 {
		return nil
	}
	validate := ValidateTemplate
	if staged {
		validate = ValidateStagedTemplate
	}
	var all []TemplateError
	var fields []IndexedTemplateError
	seen := map[string]bool{}
	for i, t := range templates {
		errs := validate(t)
		if seen[t.EventType] {
			errs = append(errs, TemplateError{EventType: t.EventType, Part: "eventType", Code: TemplateDuplicate,
				Message: "Use one template per event type."})
		}
		seen[t.EventType] = true
		for _, err := range errs {
			fields = append(fields, IndexedTemplateError{Index: i, TemplateError: err})
		}
		all = append(all, errs...)
	}
	if len(all) == 0 {
		return nil
	}
	return SettingsError{Detail: all[0].Message, Templates: fields}
}
