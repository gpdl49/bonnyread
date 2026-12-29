package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

func (app *App) ListNotificationDeliveries(ctx context.Context, target string, params gen.ListNotificationDeliveriesParams) (gen.NotificationDeliveryList, error) {
	out := gen.NotificationDeliveryList{Items: []gen.NotificationDelivery{}, NextCursor: nullable.NewNullNullable[string]()}
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		connection, err := tx.Catalog.NotificationTarget.Get(ctx, target)
		if err != nil {
			return notFound(err, "Notification connection not found.")
		}
		showOutput := connection.Impl != notificationtarget.ImplScript || requestPrincipal(ctx).HasUnscopedOwnerAssignment()
		recent, err := notify.RecentFinishedDeliveries(ctx, tx.Catalog, target)
		if err != nil {
			return err
		}
		query := tx.Catalog.NotificationDelivery.Query().Where(notificationdelivery.TargetID(target),
			notificationdelivery.Or(notificationdelivery.FinishedAtIsNil(), notificationdelivery.IDIn(recent...)))
		if params.Include != nil {
			count, err := query.Clone().Count(ctx)
			if err != nil {
				return err
			}
			out.TotalCount = &count
		}
		scope := "notification-deliveries:" + target
		if params.Cursor != nil {
			raw, err := notificationCursor(string(*params.Cursor), scope)
			id, parseErr := strconv.Atoi(raw)
			if err != nil || parseErr != nil || id <= 0 {
				return notificationCursorError()
			}
			query.Where(notificationdelivery.IDLT(id))
		}
		limit := valueOr(params.Limit, 50)
		rows, err := query.Order(ent.Desc(notificationdelivery.FieldID)).Limit(limit + 1).All(ctx)
		if err != nil {
			return err
		}
		if len(rows) > limit {
			out.NextCursor.Set(encodeNotificationCursor(scope, strconv.Itoa(rows[limit-1].ID)))
			rows = rows[:limit]
		}
		for _, row := range rows {
			out.Items = append(out.Items, deliveryResource(row, showOutput))
		}
		return nil
	})
	return out, err
}

func (app *App) TestNotificationTarget(ctx context.Context, id string, post httpapi.NotificationPost) (out gen.NotificationDelivery, replayed bool, err error) {
	var operationID string
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, readErr := tx.Catalog.NotificationTarget.Get(ctx, id)
		if readErr != nil && !ent.IsNotFound(readErr) {
			return readErr
		}
		if row != nil {
			if err := authorizeScriptTarget(ctx, row.Impl, "notification:execute"); err != nil {
				return err
			}
		}
		var err error
		operationID, replayed, err = notificationReplay(ctx, tx, post, &out)
		if replayed && !requestPrincipal(ctx).HasUnscopedOwnerAssignment() {
			out.Output = nil
		}
		if err != nil || replayed {
			return err
		}
		if readErr != nil {
			return notFound(readErr, "Notification connection not found.")
		}
		if row.Impl == notificationtarget.ImplScript && !app.notifications.AllowScripts {
			return problem(422, "validation_failed", "Script notification connections are disabled on this server.")
		}
		// Reserve the key before contacting the receiver. On an uncertain
		// outcome keep the reservation instead of issuing a second send.
		return saveNotificationReplay(ctx, tx, operationID, post.Hash, 202, nil)
	})
	if err != nil || replayed {
		return out, replayed, app.recordScopeDenied(ctx, err)
	}
	var audit *auditLog
	_, err = app.notifications.TestSend(ctx, id, requestPrincipal(ctx).UserID, func(tx *store.Tx, row *ent.NotificationDelivery) error {
		out = deliveryResource(row, true)
		audit = &auditLog{ctx: ctx, client: tx.Catalog, tx: tx}
		if err := audit.record(auditRecord{
			action: "notification.test_sent", outcome: auditevent.OutcomeOk, targetType: "notification_target", targetID: id,
			diff: map[string]any{"deliveryId": row.DeliveryID, "status": row.Status},
		}); err != nil {
			return err
		}
		if operationID != "" {
			if err := tx.Catalog.Operation.DeleteOneID(operationID).Exec(ctx); err != nil {
				return err
			}
		}
		return saveNotificationReplay(ctx, tx, operationID, post.Hash, 200, out)
	})
	if err == nil {
		audit.flush()
	}
	return out, false, notFound(err, "Notification connection not found.")
}

func deliveryResource(row *ent.NotificationDelivery, showOutput bool) gen.NotificationDelivery {
	out := gen.NotificationDelivery{
		Id: uuid.MustParse(row.DeliveryID), EventId: row.EventID, EventType: row.EventType, Test: row.Test,
		Attempt: row.Attempt, Status: gen.NotificationDeliveryStatus(row.Status), HttpStatus: row.HTTPStatus,
		UpdatedAt: row.UpdatedAt, FinishedAt: row.FinishedAt,
	}
	if row.Error != "" {
		out.Error = &row.Error
	}
	if showOutput && row.Output != "" {
		out.Output = &row.Output
	}
	return out
}

func notificationReplay(ctx context.Context, tx *store.Tx, post httpapi.NotificationPost, destination any) (string, bool, error) {
	if post.Key == "" {
		return "", false, nil
	}
	hash := sha256.Sum256([]byte(requestPrincipal(ctx).UserID + "\x00" + post.Key))
	id := "notify:" + hex.EncodeToString(hash[:])
	prior, err := tx.Catalog.Operation.Get(ctx, id)
	switch {
	case ent.IsNotFound(err):
		return id, false, nil
	case err != nil:
		return "", false, err
	case time.Since(prior.CreatedAt) >= 24*time.Hour:
		return id, false, tx.Catalog.Operation.DeleteOneID(id).Exec(ctx)
	case prior.RequestHash != post.Hash:
		return "", false, problem(422, "idempotency_key_reused", "This idempotency key was used for another request.")
	case prior.Status == 202:
		return "", false, problem(409, "idempotency_in_progress", "This notification test is still in progress.")
	default:
		return id, true, json.Unmarshal(prior.Response, destination)
	}
}

func saveNotificationReplay(ctx context.Context, tx *store.Tx, id, hash string, status int, response any) error {
	if id == "" {
		return nil
	}
	if hash == "" {
		return errors.New("notification idempotency requires a request hash")
	}
	body, err := json.Marshal(response)
	if err != nil {
		return err
	}
	return tx.Catalog.Operation.Create().SetID(id).SetRequestHash(hash).SetResponse(body).SetStatus(status).Exec(ctx)
}

func encodeNotificationCursor(scope, position string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(scope + "/" + position))
}

func notificationCursor(cursor, scope string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	kind, position, ok := strings.Cut(string(raw), "/")
	if err != nil || !ok || kind != scope || position == "" {
		return "", notificationCursorError()
	}
	return position, nil
}

func notificationCursorError() error {
	return problem(400, "cursor_mismatch", "The cursor does not match this notification list.")
}

func (app *App) ListNotificationEventTypes(context.Context) (gen.NotificationEventTypeList, error) {
	return notificationEventTypes(contract.Types), nil
}

// ListStagedNotificationEventTypes is the event catalog of the staged request
// server: the published types and the staged ones.
func (app *App) ListStagedNotificationEventTypes(context.Context) (gen.NotificationEventTypeList, error) {
	return notificationEventTypes(append(slices.Clone(contract.Types), contract.StagedTypes()...)), nil
}

func notificationEventTypes(types []contract.EventType) gen.NotificationEventTypeList {
	out := gen.NotificationEventTypeList{}
	for _, kind := range types {
		audience := gen.NotificationEventTypeAudience("media")
		if kind.Admin {
			audience = "admin"
		}
		out.Items = append(out.Items, gen.NotificationEventType{
			Audience: audience, Description: kind.Description, Id: gen.NotificationEventTypeId(kind.ID), Version: contract.Version,
			DataSchema: "#/components/schemas/" + kind.DataSchema,
		})
	}
	return out
}

func (app *App) ListNotificationTemplates(context.Context) (gen.NotificationTemplateCatalog, error) {
	return notificationTemplates(notify.TemplateEventTypes()), nil
}

// ListStagedNotificationTemplates is the template catalog of the staged
// request server, which also documents the staged types' defaults.
func (app *App) ListStagedNotificationTemplates(context.Context) (gen.NotificationTemplateCatalog, error) {
	return notificationTemplates(notify.StagedTemplateEventTypes()), nil
}

func notificationTemplates(types []contract.EventType) gen.NotificationTemplateCatalog {
	out := gen.NotificationTemplateCatalog{Items: []gen.NotificationTemplateDefault{}}
	for _, kind := range types {
		variables := notify.Variables(kind.ID)
		item := gen.NotificationTemplateDefault{
			EventType: kind.ID, Description: kind.Description, Template: templateResource(notify.DefaultTemplate(kind.ID)),
			Variables: make([]gen.NotificationTemplateVariable, 0, len(variables)),
		}
		for _, variable := range variables {
			item.Variables = append(item.Variables, gen.NotificationTemplateVariable{
				Name: variable.Name, Type: gen.NotificationTemplateVariableType(variable.Type), Description: variable.Description,
			})
		}
		out.Items = append(out.Items, item)
	}
	return out
}

// PreviewNotificationTemplate renders against a synthetic event only.
func (app *App) PreviewNotificationTemplate(_ context.Context, input gen.NotificationTemplate) (gen.NotificationTemplatePreview, error) {
	return app.previewNotificationTemplate(input, notify.ValidateTemplate)
}

func (app *App) previewNotificationTemplate(input gen.NotificationTemplate, validate func(contract.Template) []notify.TemplateError) (gen.NotificationTemplatePreview, error) {
	template := notificationTemplate(input)
	if errs := validate(template); len(errs) != 0 {
		return gen.NotificationTemplatePreview{}, templateProblem("", errs)
	}
	rendered, err := notify.Render(template, notify.SyntheticEvent(template.EventType, app.notifications.Instance, time.Now()))
	if err != nil {
		return gen.NotificationTemplatePreview{}, problem(422, "template_invalid", "The template could not be rendered.")
	}
	out := gen.NotificationTemplatePreview{EventType: template.EventType, Subject: rendered.Subject, Text: rendered.Text}
	if rendered.HTML != "" {
		out.Html = &rendered.HTML
	}
	return out, nil
}
