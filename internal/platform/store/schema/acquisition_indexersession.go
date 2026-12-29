package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// SessionCookie is one persisted tracker session cookie.
type SessionCookie struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Path     string `json:"path,omitempty"`
	Domain   string `json:"domain,omitempty"`
	Expires  int64  `json:"expires,omitempty"` // Unix ms; zero means the 30-day default
	Secure   bool   `json:"secure,omitempty"`
	HTTPOnly bool   `json:"httpOnly,omitempty"`
}

// IndexerSession is a Cardigann indexer's tracker session, shared by every
// node and kept across restarts (ACQ-118). Login is single-flight through the
// row-claim primitive on lock_holder/lock_until_ms (ACQ-120, PLT-062).
type IndexerSession struct{ ent.Schema }

func (IndexerSession) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		// fingerprint binds the session to the definition body, base URL and
		// settings it was obtained with; a change starts a new session.
		field.String("fingerprint").Default(""),
		field.JSON("cookies", []SessionCookie{}).Sensitive().Optional(),
		field.String("user_agent").Default(""),
		field.Int64("obtained_at_ms").Default(0),
		field.String("obtained_by").Default(""), // login, user or solver
		// revision changes with every login so waiters see a new result.
		field.String("revision").Default(""),
		// captcha is the pending challenge (engine.Captcha as JSON) (ACQ-122).
		field.Text("captcha").Sensitive().Optional().Nillable(),
		field.Int64("captcha_at_ms").Default(0),
		field.String("lock_holder").Optional().Nillable(),
		field.Int64("lock_until_ms").Default(0),
	}
}

func (IndexerSession) Indexes() []ent.Index {
	return []ent.Index{index.Fields("indexer_id").Unique()}
}
