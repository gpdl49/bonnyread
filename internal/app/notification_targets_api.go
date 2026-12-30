package app

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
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

func readNotificationTarget(ctx context.Context, catalog *ent.Client, id string) (*ent.NotificationTarget, error) {
	row, err := notify.ReadTarget(ctx, catalog, id)
	return row, notFound(err, "Notification connection not found.")
}

func (app *App) GetNotificationTarget(ctx context.Context, id string) (gen.NotificationTarget, error) {
	return app.getNotificationTarget(ctx, id, false)
}

func (app *App) getNotificationTarget(ctx context.Context, id string, stagedTemplates bool) (out gen.NotificationTarget, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		query := notify.TargetQuery(tx.Catalog)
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
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
		var owner string
		if input.OwnerUserId != nil {
			owner = input.OwnerUserId.String()
		}
		fields := gen.NotificationTargetUpdate{
			Name: &input.Name, Enabled: input.Enabled, Urls: input.Urls,
			SigningSecret: input.SigningSecret, ScriptPath: input.ScriptPath, ScriptArguments: input.ScriptArguments,
			ScriptTimeoutSeconds: input.ScriptTimeoutSeconds, MinimumSeverity: input.MinimumSeverity,
			Subscriptions: input.Subscriptions, Email: input.Email, Templates: input.Templates, Message: input.Message,
		}
		row, err := app.notifications.NewTarget(ctx, tx, notificationtarget.Impl(input.Driver), owner, notificationPatch(fields), stagedTemplates, func(err error) error {
			return notFound(err, "Notification owner not found.")
		})
		if err != nil {
			return notificationSettingsProblem(err)
		}
		if err := notificationChange(ctx, tx, audit, row.ID, "created"); err != nil {
			return err
		}
		row, err = readNotificationTarget(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		notify.RegisterTargetSecrets(row)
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
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
		if err := app.notifications.UpdateTarget(ctx, tx, row, notificationPatch(fields), stagedTemplates); err != nil {
			return notificationSettingsProblem(err)
		}
		if err := notificationChange(ctx, tx, audit, row.ID, "updated"); err != nil {
			return err
		}
		row, err = readNotificationTarget(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		notify.RegisterTargetSecrets(row)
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
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
		if err := app.notifications.DeleteTarget(ctx, tx, id); err != nil {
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
	return authorizeTarget(ctx, permission, access.Target{RequiresUnscopedOwner: true})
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

func notificationPatch(fields gen.NotificationTargetUpdate) notify.TargetUpdate {
	out := notify.TargetUpdate{
		Name: fields.Name, Enabled: fields.Enabled, Urls: fields.Urls, ScriptPath: fields.ScriptPath,
		ScriptArguments: fields.ScriptArguments, ScriptTimeoutSeconds: fields.ScriptTimeoutSeconds,
		SigningSecret: notificationSecret(fields.SigningSecret),
	}
	if fields.MinimumSeverity != nil {
		value := notificationtarget.MinSeverity(*fields.MinimumSeverity)
		out.MinimumSeverity = &value
	}
	if fields.Email != nil {
		email := fields.Email
		out.Email = &notify.EmailSettings{
			Host: email.Host, Port: email.Port, Security: string(email.Security), From: email.From, To: email.To, ReplyTo: email.ReplyTo,
			Username: notificationSecret(email.Username), Password: notificationSecret(email.Password),
		}
	}
	if fields.Message != nil {
		message := fields.Message
		out.Message = &notify.MessageSettings{AccessToken: notificationSecret(message.AccessToken), Recipient: notificationSecret(message.Recipient), Tags: message.Tags}
		if message.Priority.IsSpecified() {
			var priority *int
			if v, err := message.Priority.Get(); err == nil {
				priority = &v
			}
			out.Message.Priority = &priority
		}
		if message.PathMappings != nil {
			var mappings []contract.PathMapping
			for _, m := range *message.PathMappings {
				mappings = append(mappings, contract.PathMapping{From: m.From, To: m.To})
			}
			out.Message.PathMappings = &mappings
		}
	}
	if fields.Subscriptions != nil {
		var subs []notify.Subscription
		for _, sub := range *fields.Subscriptions {
			subs = append(subs, notify.Subscription{EventPattern: sub.EventPattern, Filter: subscriptionFilter(sub.Filter)})
		}
		out.Subscriptions = &subs
	}
	if fields.Templates != nil {
		templates := notificationTemplatesInput(*fields.Templates)
		out.Templates = &templates
	}
	return out
}

func notificationSecret(value nullable.Nullable[string]) *string {
	if !value.IsSpecified() {
		return nil
	}
	text, _ := value.Get()
	return &text
}

func notificationTemplatesInput(templates []gen.NotificationTemplate) []contract.Template {
	out := make([]contract.Template, 0, len(templates))
	for _, t := range templates {
		out = append(out, notificationTemplate(t))
	}
	return out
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
	return notificationSettingsProblem(notify.ValidateTemplates(notificationTemplatesInput(templates), staged))
}

func notificationSettingsProblem(err error) error {
	var failure notify.SettingsError
	if !errors.As(err, &failure) {
		return err
	}
	if len(failure.Templates) == 0 {
		return problem(422, "validation_failed", failure.Detail)
	}
	fields := make([]httpapi.FieldError, 0, len(failure.Templates))
	for _, item := range failure.Templates {
		fields = append(fields, httpapi.FieldError{Pointer: "/templates/" + strconv.Itoa(item.Index) + "/" + item.Part, Code: item.Code, Message: item.Message})
	}
	return &httpapi.Problem{Status: 422, Code: "template_invalid", Detail: failure.Detail, Errors: fields}
}

func auditNotificationRead(audit *identity.AuditSink, id string) error {
	return audit.Record(identity.AuditRecord{Action: "notification.settings_read", Outcome: auditevent.OutcomeOk, TargetType: "notification_target", TargetID: id})
}

func notificationChange(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id, change string) error {
	if err := audit.Record(identity.AuditRecord{Action: "notification." + change, Outcome: auditevent.OutcomeOk, TargetType: "notification_target", TargetID: id}); err != nil {
		return err
	}
	return notify.PublishTargetChange(ctx, tx, id, change)
}
