package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
)

type NotificationTarget struct{ ent.Schema }

func (NotificationTarget) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty(),
		field.String("proxy_id").Optional().Nillable(),
		field.Enum("impl").Values("webhook", "script", "alertmanager", "email",
			"discord", "slack", "telegram", "ntfy", "gotify", "pushover", "apprise", "kavita",
			// Media-server library refresh (06-import.md IMP-078).
			"plex", "jellyfin", "emby", "kodi").Immutable(),
		field.String("owner_user_id").Default("").Immutable(),
		field.Bool("enabled").Default(true),
		field.JSON("urls", []string{}).Sensitive(),
		field.String("signing_secret").Sensitive().Default(""),
		field.String("script_path").Default(""),
		field.JSON("script_args", []string{}).Sensitive(),
		field.Int("script_timeout").Default(60),
		field.Enum("min_severity").Values("info", "warning", "error").Default("warning"),
		field.Int("failures").Default(0),
		field.Time("disabled_until").Optional().Nillable(),
		field.String("last_error").Default(""),
		field.Int("version").Default(1),
		// Email targets only. SMTP credentials are write-only and sanitised.
		field.JSON("email", contract.Email{}).Optional(),
		field.String("smtp_username").Sensitive().Default(""),
		field.String("smtp_password").Sensitive().Default(""),
		// Per-event Mustache overrides of the default templates (OPN-136).
		field.JSON("templates", []contract.Template{}).Optional(),
		// Chat, push and Kavita drivers (PLT-079). The access token (bot,
		// application or API token) and the recipient (chat ID, topic or user
		// key) are write-only and sanitised; message holds the other options.
		field.String("access_token").Sensitive().Default(""),
		field.String("recipient").Sensitive().Default(""),
		field.JSON("message", contract.Message{}).Optional(),
	}
}

func (NotificationTarget) Edges() []ent.Edge {
	cascade := entsql.OnDelete(entsql.Cascade)
	return []ent.Edge{
		edge.To("subscriptions", NotificationSubscription.Type).Annotations(cascade),
		edge.To("deliveries", NotificationDelivery.Type).Annotations(cascade),
	}
}

type NotificationSubscription struct{ ent.Schema }

func (NotificationSubscription) Fields() []ent.Field {
	return []ent.Field{
		field.String("target_id").Immutable(),
		field.String("event_pattern").NotEmpty().Immutable(),
		field.JSON("filter", contract.Filter{}).Immutable(),
	}
}

func (NotificationSubscription) Edges() []ent.Edge {
	return []ent.Edge{edge.From("target", NotificationTarget.Type).Ref("subscriptions").Field("target_id").Unique().Required().Immutable()}
}

func (NotificationSubscription) Indexes() []ent.Index {
	return []ent.Index{index.Fields("target_id")}
}

type NotificationDelivery struct{ ent.Schema }

func (NotificationDelivery) Fields() []ent.Field {
	return []ent.Field{
		field.String("target_id").Immutable(),
		field.String("event_id").NotEmpty().Immutable(),
		field.String("event_type").NotEmpty().Immutable(),
		field.String("delivery_id").NotEmpty().Unique().Immutable(),
		field.Bool("test").Default(false).Immutable(),
		field.Int("attempt").Default(0),
		field.Enum("status").Values("queued", "retrying", "sent", "failed", "dropped", "skipped").Default("queued"),
		field.Int("http_status").Optional().Nillable(),
		field.String("error").Default(""),
		field.Text("output").Default(""),
		field.Time("updated_at").Default(time.Now),
		field.Time("finished_at").Optional().Nillable(),
		// refresh holds the changed files of a media-server refresh delivery
		// (IMP-078); the first delivery job after the debounce sends every
		// pending one of its target in one batch.
		field.JSON("refresh", []contract.RefreshPath{}).Optional(),
	}
}

func (NotificationDelivery) Edges() []ent.Edge {
	return []ent.Edge{edge.From("target", NotificationTarget.Type).Ref("deliveries").Field("target_id").Unique().Required().Immutable()}
}

func (NotificationDelivery) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("target_id", "event_id").Unique(),
		index.Fields("target_id", "finished_at", "id"),
	}
}

// NotificationJobFailure records which terminal River workflow failures have
// already been published by the notification schedule.
type NotificationJobFailure struct{ ent.Schema }

func (NotificationJobFailure) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").Positive().Immutable(),
		field.Time("finalized_at").Immutable(),
	}
}

func (NotificationJobFailure) Indexes() []ent.Index {
	return []ent.Index{index.Fields("finalized_at")}
}
