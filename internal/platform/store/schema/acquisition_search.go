package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type Search struct{ ent.Schema }

func (Search) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int64("item_id").Positive().Immutable(),
		field.Enum("state").Values("queued", "succeeded", "failed").Default("queued"),
		field.JSON("releases", []model.Release{}).Optional(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}
