package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationsubscription"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/oapi-codegen/nullable"
)

var _ httpapi.NotificationBackend = (*App)(nil)

func notificationTag(version int) string { return strconv.Quote(strconv.Itoa(version)) }

func notificationResource(row *ent.NotificationTarget, showScriptPath, stagedTemplates bool) gen.NotificationTarget {
	out := gen.NotificationTarget{
		Id: uuid.MustParse(row.ID), Driver: gen.NotificationDriver(row.Impl), Name: row.Name,
		Enabled: row.Enabled, Version: row.Version, DisabledUntil: row.DisabledUntil,
		UrlsSet: len(row.Urls) != 0, SigningSecretSet: row.SigningSecret != "",
		ScriptArgumentsSet: len(row.ScriptArgs) != 0,
		Subscriptions:      make([]gen.NotificationSubscription, 0, len(row.Edges.Subscriptions)),
	}
	if row.OwnerUserID != "" {
		id := uuid.MustParse(row.OwnerUserID)
		out.OwnerUserId = &id
	}
	if row.LastError != "" {
		out.LastError = &row.LastError
	}
	if row.Impl == notificationtarget.ImplScript {
		out.ScriptTimeoutSeconds = &row.ScriptTimeout
		if showScriptPath {
			out.ScriptPath = &row.ScriptPath
		}
	}
	if row.Impl == notificationtarget.ImplAlertmanager {
		severity := gen.NotificationSeverity(row.MinSeverity)
		out.MinimumSeverity = &severity
	}
	if row.Impl == notificationtarget.ImplEmail {
		email := gen.NotificationEmail{
			Host: row.Email.Host, Port: row.Email.Port, Security: gen.NotificationEmailSecurity(row.Email.Security),
			From: row.Email.From, To: slices.Clone(row.Email.To),
			UsernameSet: row.SMTPUsername != "", PasswordSet: row.SMTPPassword != "",
		}
		if email.To == nil {
			email.To = []string{}
		}
		if row.Email.ReplyTo != "" {
			email.ReplyTo = &row.Email.ReplyTo
		}
		out.Email = &email
	}
	if notify.IsMessageDriver(row.Impl) {
		message := gen.NotificationMessage{
			AccessTokenSet: row.AccessToken != "", RecipientSet: row.Recipient != "",
			Priority: row.Message.Priority, Tags: slices.Clone(row.Message.Tags),
		}
		if message.Tags == nil {
			message.Tags = []string{}
		}
		if notify.IsRefreshDriver(row.Impl) {
			mappings := make([]gen.NotificationPathMapping, 0, len(row.Message.PathMappings))
			for _, m := range row.Message.PathMappings {
				mappings = append(mappings, gen.NotificationPathMapping{From: m.From, To: m.To})
			}
			message.PathMappings = &mappings
		}
		out.Message = &message
	}
	if notify.Templated(row.Impl) {
		templates := make([]gen.NotificationTemplate, 0, len(row.Templates))
		for _, t := range row.Templates {
			if notify.TemplateTypeAvailable(t.EventType, stagedTemplates) {
				templates = append(templates, templateResource(t))
			}
		}
		out.Templates = &templates
	}
	for _, sub := range row.Edges.Subscriptions {
		filter := sub.Filter
		input := gen.NotificationSubscription{EventPattern: sub.EventPattern}
		if filter.OwnOnly || filter.MinSeverity != "" || len(filter.Tags)+len(filter.Slots)+len(filter.MediaKinds) != 0 {
			outFilter := gen.NotificationFilter{}
			if filter.OwnOnly {
				outFilter.OwnOnly = &filter.OwnOnly
			}
			if filter.MinSeverity != "" {
				severity := gen.NotificationSeverity(filter.MinSeverity)
				outFilter.MinSeverity = &severity
			}
			if len(filter.Tags) != 0 {
				outFilter.Tags = &filter.Tags
			}
			if len(filter.Slots) != 0 {
				outFilter.Slots = &filter.Slots
			}
			if len(filter.MediaKinds) != 0 {
				kinds := make([]gen.NotificationFilterMediaKinds, len(filter.MediaKinds))
				for i, kind := range filter.MediaKinds {
					kinds[i] = gen.NotificationFilterMediaKinds(kind)
				}
				outFilter.MediaKinds = &kinds
			}
			input.Filter = &outFilter
		}
		out.Subscriptions = append(out.Subscriptions, input)
	}
	return out
}

func notificationQuery(catalog *ent.Client) *ent.NotificationTargetQuery {
	return catalog.NotificationTarget.Query().WithSubscriptions(func(query *ent.NotificationSubscriptionQuery) {
		query.Order(ent.Asc(notificationsubscription.FieldID))
	})
}

func readNotificationTarget(ctx context.Context, catalog *ent.Client, id string) (*ent.NotificationTarget, error) {
	row, err := notificationQuery(catalog).Where(notificationtarget.ID(id)).Only(ctx)
	return row, notFound(err, "Notification connection not found.")
}

func (app *App) GetNotificationTarget(ctx context.Context, id string) (gen.NotificationTarget, error) {
	return app.getNotificationTarget(ctx, id, false)
}

func (app *App) getNotificationTarget(ctx context.Context, id string, stagedTemplates bool) (out gen.NotificationTarget, err error) {
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := readNotificationTarget(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		out = notificationResource(row, requestPrincipal(ctx).HasUnscopedOwnerAssignment(), stagedTemplates)
		return auditNotificationRead(audit, id)
	})
	return out, err
}

func (app *App) ListNotificationTargets(ctx context.Context, params gen.ListNotificationTargetsParams) (gen.NotificationTargetList, error) {
	return app.listNotificationTargets(ctx, params, false)
}

func (app *App) listNotificationTargets(ctx context.Context, params gen.ListNotificationTargetsParams, stagedTemplates bool) (gen.NotificationTargetList, error) {
	out := gen.NotificationTargetList{Items: []gen.NotificationTarget{}, NextCursor: nullable.NewNullNullable[string]()}
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		query := notificationQuery(tx.Catalog)
		if params.Include != nil {
			count, err := query.Clone().Count(ctx)
			if err != nil {
				return err
			}
			out.TotalCount = &count
		}
		if params.Cursor != nil {
			id, err := notificationCursor(string(*params.Cursor), "notification-targets")
			if _, idErr := uuid.Parse(id); err != nil || idErr != nil {
				return notificationCursorError()
			}
			query.Where(notificationtarget.IDGT(id))
		}
		limit := valueOr(params.Limit, 50)
		rows, err := query.Order(ent.Asc(notificationtarget.FieldID)).Limit(limit + 1).All(ctx)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			out.NextCursor.Set(encodeNotificationCursor("notification-targets", rows[limit-1].ID))
			rows = rows[:limit]
		}
		for _, row := range rows {
			out.Items = append(out.Items, notificationResource(row, requestPrincipal(ctx).HasUnscopedOwnerAssignment(), stagedTemplates))
		}
		return auditNotificationRead(audit, "")
	})
	return out, err
}

func (app *App) CreateNotificationTarget(ctx context.Context, input gen.NotificationTargetCreate, post httpapi.NotificationPost) (gen.NotificationTarget, bool, error) {
	return app.createNotificationTarget(ctx, input, post, false)
}

func (app *App) createNotificationTarget(ctx context.Context, input gen.NotificationTargetCreate, post httpapi.NotificationPost, stagedTemplates bool) (out gen.NotificationTarget, replayed bool, err error) {
	if err := authorizeScriptTarget(ctx, notificationtarget.Impl(input.Driver), "notification:create"); err != nil {
		return out, false, app.recordScopeDenied(ctx, err)
	}
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		idempotencyID, prior, err := notificationReplay(ctx, tx, post, &out)
		if err != nil {
			return err
		}
		if prior {
			if err := validateTemplates(valueOr(input.Templates, nil), stagedTemplates); err != nil {
				return err
			}
			replayed = true
			return nil
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		row := &ent.NotificationTarget{ID: id.String(), Impl: notificationtarget.Impl(input.Driver),
			Enabled: true, Version: 1, ScriptTimeout: 60, MinSeverity: notificationtarget.MinSeverityWarning}
		if input.OwnerUserId != nil {
			row.OwnerUserID = input.OwnerUserId.String()
			if _, err := tx.Catalog.User.Get(ctx, row.OwnerUserID); err != nil {
				return notFound(err, "Notification owner not found.")
			}
		}
		if row.Impl == notificationtarget.ImplScript && !app.notifications.AllowScripts {
			return problem(422, "validation_failed", "Script notification connections are disabled on this server.")
		}
		if row.Impl == notificationtarget.ImplWebhook && !input.SigningSecret.IsSpecified() {
			var secret [32]byte
			rand.Read(secret[:])
			row.SigningSecret = base64.RawURLEncoding.EncodeToString(secret[:])
		}
		fields := gen.NotificationTargetUpdate{
			Name: &input.Name, Enabled: input.Enabled, Urls: input.Urls,
			SigningSecret: input.SigningSecret, ScriptPath: input.ScriptPath, ScriptArguments: input.ScriptArguments,
			ScriptTimeoutSeconds: input.ScriptTimeoutSeconds, MinimumSeverity: input.MinimumSeverity,
			Subscriptions: input.Subscriptions, Email: input.Email, Templates: input.Templates, Message: input.Message,
		}
		if err := app.applyNotificationSettings(row, fields, stagedTemplates); err != nil {
			return err
		}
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
		if err := notificationChange(ctx, tx, audit, row.ID, "created"); err != nil {
			return err
		}
		row, err = readNotificationTarget(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		registerNotificationSecrets(row)
		out = notificationResource(row, requestPrincipal(ctx).HasUnscopedOwnerAssignment(), stagedTemplates)
		return saveNotificationReplay(ctx, tx, idempotencyID, post.Hash, 201, out)
	})
	return out, replayed, err
}

func (app *App) UpdateNotificationTarget(ctx context.Context, id, tag string, fields gen.NotificationTargetUpdate) (gen.NotificationTarget, error) {
	return app.updateNotificationTarget(ctx, id, tag, fields, false)
}

func (app *App) updateNotificationTarget(ctx context.Context, id, tag string, fields gen.NotificationTargetUpdate, stagedTemplates bool) (out gen.NotificationTarget, err error) {
	unlock, err := app.notifications.LockTarget(ctx, id)
	if err != nil {
		return out, err
	}
	defer unlock()
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := readNotificationTarget(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := authorizeScriptTarget(ctx, row.Impl, "notification:update"); err != nil {
			return err
		}
		if err := checkNotificationTag(row, tag); err != nil {
			return err
		}
		if err := app.applyNotificationSettings(row, fields, stagedTemplates); err != nil {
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
		if err := app.notifications.ClearIssue(ctx, tx, id); err != nil {
			return err
		}
		if err := notificationChange(ctx, tx, audit, row.ID, "updated"); err != nil {
			return err
		}
		row, err = readNotificationTarget(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		registerNotificationSecrets(row)
		out = notificationResource(row, requestPrincipal(ctx).HasUnscopedOwnerAssignment(), stagedTemplates)
		return nil
	})
	return out, app.recordScopeDenied(ctx, err)
}

func (app *App) DeleteNotificationTarget(ctx context.Context, id, tag string) error {
	unlock, err := app.notifications.LockTarget(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := readNotificationTarget(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := authorizeScriptTarget(ctx, row.Impl, "notification:delete"); err != nil {
			return err
		}
		if err := checkNotificationTag(row, tag); err != nil {
			return err
		}
		if err := tx.Catalog.NotificationTarget.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		if err := app.notifications.ClearIssue(ctx, tx, id); err != nil {
			return err
		}
		return notificationChange(ctx, tx, audit, id, "deleted")
	})
	return app.recordScopeDenied(ctx, err)
}

func authorizeScriptTarget(ctx context.Context, implementation notificationtarget.Impl, permission string) error {
	if implementation != notificationtarget.ImplScript {
		return nil
	}
	return authorizeTarget(ctx, permission, httpapi.Target{RequiresUnscopedOwner: true})
}

func checkNotificationTag(row *ent.NotificationTarget, tag string) error {
	if tag == "" {
		return problem(428, "precondition_required", "Send the current notification ETag in If-Match.")
	}
	current := notificationTag(row.Version)
	if !slices.ContainsFunc(strings.Split(tag, ","), func(token string) bool { return strings.TrimSpace(token) == current }) {
		return &httpapi.NotificationPrecondition{ETag: current}
	}
	return nil
}

func (app *App) applyNotificationSettings(row *ent.NotificationTarget, fields gen.NotificationTargetUpdate, stagedTemplates bool) error {
	row.Name = strings.TrimSpace(valueOr(fields.Name, row.Name))
	row.Enabled = valueOr(fields.Enabled, row.Enabled)
	row.Urls = valueOr(fields.Urls, row.Urls)
	row.ScriptPath = valueOr(fields.ScriptPath, row.ScriptPath)
	row.ScriptArgs = valueOr(fields.ScriptArguments, row.ScriptArgs)
	row.ScriptTimeout = valueOr(fields.ScriptTimeoutSeconds, row.ScriptTimeout)
	row.MinSeverity = notificationtarget.MinSeverity(valueOr(fields.MinimumSeverity, gen.NotificationSeverity(row.MinSeverity)))
	if fields.SigningSecret.IsSpecified() {
		row.SigningSecret, _ = fields.SigningSecret.Get()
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
	if err := app.validateNotificationSettings(row, fields, stagedTemplates); err != nil {
		return err
	}
	if fields.Templates != nil {
		templates := make([]contract.Template, 0, len(*fields.Templates))
		// Preserve staged overrides when a shipped server edits the published settings.
		if !stagedTemplates {
			for _, t := range row.Templates {
				if notify.TemplateTypeAvailable(t.EventType, true) && !notify.TemplateTypeAvailable(t.EventType, false) {
					templates = append(templates, t)
				}
			}
		}
		for _, t := range *fields.Templates {
			templates = append(templates, notificationTemplate(t))
		}
		row.Templates = templates
	}
	return nil
}

var patternSyntax = regexp.MustCompile(`^(\*|[a-z][a-z_0-9]*(\.[a-z][a-z_0-9]*)*(\.[a-z][a-z_0-9]*|\.\*))$`)

func (app *App) validateNotificationSettings(row *ent.NotificationTarget, fields gen.NotificationTargetUpdate, stagedTemplates bool) error {
	invalid := func(detail string) error { return problem(422, "validation_failed", detail) }
	if row.Name == "" {
		return invalid("Enter a notification connection name.")
	}
	hasScriptFields := fields.ScriptPath != nil || fields.ScriptArguments != nil || fields.ScriptTimeoutSeconds != nil
	if row.Impl != notificationtarget.ImplEmail && fields.Email != nil {
		return invalid("Only email connections accept SMTP settings.")
	}
	if !notify.Templated(row.Impl) && fields.Templates != nil {
		return invalid("Only email and message connections accept templates.")
	}
	if !notify.IsMessageDriver(row.Impl) && fields.Message != nil {
		return invalid("Only message connections accept message settings.")
	}
	switch row.Impl {
	case notificationtarget.ImplWebhook:
		if len(row.Urls) != 1 || hasScriptFields || fields.MinimumSeverity != nil {
			return invalid("Webhooks need one URL and accept signing and subscription settings.")
		}
	case notificationtarget.ImplAlertmanager:
		if len(row.Urls) == 0 || len(row.Urls) > 8 || hasScriptFields || fields.SigningSecret.IsSpecified() ||
			row.OwnerUserID != "" || len(valueOr(fields.Subscriptions, nil)) != 0 {
			return invalid("Alertmanager uses system connections with URLs and a minimum severity.")
		}
	case notificationtarget.ImplEmail:
		if len(row.Urls) != 0 || hasScriptFields || fields.SigningSecret.IsSpecified() || fields.MinimumSeverity != nil {
			return invalid("Email connections need SMTP settings, recipients and subscriptions.")
		}
		if err := notify.ValidateEmail(row.Email); err != nil {
			return invalid(err.Error())
		}
		if err := validateTemplates(valueOr(fields.Templates, nil), stagedTemplates); err != nil {
			return err
		}
	case notificationtarget.ImplScript:
		if !app.notifications.AllowScripts && row.Enabled {
			return invalid("Script notification connections are disabled on this server.")
		}
		if !filepath.IsAbs(row.ScriptPath) || strings.ContainsRune(row.ScriptPath, 0) || row.ScriptTimeout < 1 ||
			row.ScriptTimeout > 60 || fields.Urls != nil || fields.SigningSecret.IsSpecified() || fields.MinimumSeverity != nil ||
			slices.ContainsFunc(row.ScriptArgs, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
			return invalid("Scripts need an absolute executable path, arguments and a timeout up to 60 seconds.")
		}
	case notificationtarget.ImplDiscord, notificationtarget.ImplSlack, notificationtarget.ImplTelegram,
		notificationtarget.ImplNtfy, notificationtarget.ImplGotify, notificationtarget.ImplPushover,
		notificationtarget.ImplApprise, notificationtarget.ImplKavita,
		notificationtarget.ImplPlex, notificationtarget.ImplJellyfin, notificationtarget.ImplEmby, notificationtarget.ImplKodi:
		if hasScriptFields || fields.SigningSecret.IsSpecified() || fields.MinimumSeverity != nil {
			return invalid("Message connections accept a URL, message settings, templates and subscriptions.")
		}
		if err := notify.ValidateMessage(row.Impl, row.Urls, row.AccessToken, row.Recipient, row.Message); err != nil {
			return invalid(err.Error())
		}
		if err := validateTemplates(valueOr(fields.Templates, nil), stagedTemplates); err != nil {
			return err
		}
	default:
		return invalid("Choose a supported notification driver.")
	}
	for _, endpoint := range row.Urls {
		if err := notify.ValidateURL(endpoint); err != nil {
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
		filter := subscriptionFilter(sub.Filter)
		if filter.OwnOnly && row.OwnerUserID == "" {
			return invalid("An own-only subscription requires a connection owner.")
		}
	}
	return nil
}

func subscriptionFilter(filter *gen.NotificationFilter) contract.Filter {
	if filter == nil {
		return contract.Filter{}
	}
	out := contract.Filter{
		Tags: valueOr(filter.Tags, nil), Slots: valueOr(filter.Slots, nil),
		MinSeverity: string(valueOr(filter.MinSeverity, "")), OwnOnly: valueOr(filter.OwnOnly, false),
	}
	for _, kind := range valueOr(filter.MediaKinds, nil) {
		out.MediaKinds = append(out.MediaKinds, string(kind))
	}
	return out
}

func replaceSubscriptions(ctx context.Context, tx *store.Tx, id string, fields *[]gen.NotificationSubscription) error {
	if fields == nil {
		return nil
	}
	if _, err := tx.Catalog.NotificationSubscription.Delete().Where(notificationsubscription.TargetID(id)).Exec(ctx); err != nil {
		return err
	}
	for _, sub := range *fields {
		if err := tx.Catalog.NotificationSubscription.Create().SetTargetID(id).SetEventPattern(sub.EventPattern).
			SetFilter(subscriptionFilter(sub.Filter)).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func registerNotificationSecrets(row *ent.NotificationTarget) {
	metrics.Secrets.Add(row.SigningSecret)
	metrics.Secrets.Add(row.Urls...)
	metrics.Secrets.Add(row.ScriptArgs...)
	metrics.Secrets.Add(row.SMTPUsername, row.SMTPPassword)
	metrics.Secrets.Add(row.AccessToken, row.Recipient)
}

func applyMessageSettings(row *ent.NotificationTarget, input gen.NotificationMessageSettings) {
	// The token and recipient are write-only: omitted keeps, null clears, a
	// value replaces. Priority follows the same rule; tags are replaced when sent.
	if input.AccessToken.IsSpecified() {
		row.AccessToken, _ = input.AccessToken.Get()
	}
	if input.Recipient.IsSpecified() {
		row.Recipient, _ = input.Recipient.Get()
		row.Recipient = strings.TrimSpace(row.Recipient)
	}
	if input.Priority.IsSpecified() {
		row.Message.Priority = nil
		if priority, err := input.Priority.Get(); err == nil {
			row.Message.Priority = &priority
		}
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

func applyEmailSettings(row *ent.NotificationTarget, input gen.NotificationEmailSettings) {
	security := string(input.Security)
	to := make([]string, 0, len(input.To))
	for _, address := range input.To {
		to = append(to, strings.TrimSpace(address))
	}
	row.Email = contract.Email{
		Host: strings.TrimSpace(input.Host), Port: valueOr(input.Port, notify.DefaultSMTPPort(security)), Security: security,
		From: strings.TrimSpace(input.From), To: to, ReplyTo: strings.TrimSpace(valueOr(input.ReplyTo, "")),
	}
	// Credentials are write-only: omitted keeps, null clears, a value replaces.
	if input.Username.IsSpecified() {
		row.SMTPUsername, _ = input.Username.Get()
	}
	if input.Password.IsSpecified() {
		row.SMTPPassword, _ = input.Password.Get()
	}
}

func notificationTemplate(t gen.NotificationTemplate) contract.Template {
	return contract.Template{EventType: t.EventType, Subject: t.Subject, Text: t.Text, HTML: valueOr(t.Html, "")}
}

func templateResource(t contract.Template) gen.NotificationTemplate {
	out := gen.NotificationTemplate{EventType: t.EventType, Subject: t.Subject, Text: t.Text}
	if t.HTML != "" {
		out.Html = &t.HTML
	}
	return out
}

// templateProblem reports every template error with a stable code
// (template_invalid) and a JSON pointer into the request body.
func templateProblem(prefix string, errs []notify.TemplateError) error {
	fields := make([]httpapi.FieldError, 0, len(errs))
	for _, err := range errs {
		fields = append(fields, httpapi.FieldError{Pointer: prefix + "/" + err.Part, Code: err.Code, Message: err.Message})
	}
	return &httpapi.Problem{Status: 422, Code: "template_invalid", Detail: errs[0].Message, Errors: fields}
}

func validateTemplates(templates []gen.NotificationTemplate, staged bool) error {
	if len(templates) == 0 {
		return nil
	}
	validate := notify.ValidateTemplate
	if staged {
		validate = notify.ValidateStagedTemplate
	}
	var all []notify.TemplateError
	var fields []httpapi.FieldError
	seen := map[string]bool{}
	for i, t := range templates {
		prefix := "/templates/" + strconv.Itoa(i)
		errs := validate(notificationTemplate(t))
		if seen[t.EventType] {
			errs = append(errs, notify.TemplateError{EventType: t.EventType, Part: "eventType", Code: notify.TemplateDuplicate,
				Message: "Use one template per event type."})
		}
		seen[t.EventType] = true
		for _, err := range errs {
			fields = append(fields, httpapi.FieldError{Pointer: prefix + "/" + err.Part, Code: err.Code, Message: err.Message})
		}
		all = append(all, errs...)
	}
	if len(all) == 0 {
		return nil
	}
	return &httpapi.Problem{Status: 422, Code: "template_invalid", Detail: all[0].Message, Errors: fields}
}

func auditNotificationRead(audit *auditLog, id string) error {
	return audit.record(auditRecord{action: "notification.settings_read", outcome: auditevent.OutcomeOk, targetType: "notification_target", targetID: id})
}

func notificationChange(ctx context.Context, tx *store.Tx, audit *auditLog, id, change string) error {
	if err := audit.record(auditRecord{action: "notification." + change, outcome: auditevent.OutcomeOk, targetType: "notification_target", targetID: id}); err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", "notification.changed", map[string]string{"id": id, "action": change})
}
