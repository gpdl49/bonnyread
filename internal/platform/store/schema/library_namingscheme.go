package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// NamingScheme is a user naming scheme (IMP-067). The built-in scheme is code
// and has no row.
type NamingScheme struct{ ent.Schema }

func (NamingScheme) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Enum("kind").Values("movie", "tv").Immutable(),
		field.String("name").NotEmpty().MaxLen(64),
		field.JSON("templates", model.NamingTemplates{}),
		field.JSON("options", model.NamingOptions{}),
		field.JSON("source_preset", &model.NamingPresetSource{}).Optional(),
		field.Int("version").Positive().Default(1),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now),
	}
}

func (NamingScheme) Indexes() []ent.Index {
	return []ent.Index{index.Fields("kind", "name").Unique()}
}
