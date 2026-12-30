// Package feedmatch finds the catalog owners a parsed RSS name may refer to.
package feedmatch

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// Key treats common release-name separators alike. Catalog keys preserve
// punctuation, so the lookup uses a range on the first token and then compares
// the complete key before passing a title to evaluation.
func Key(name string) string {
	return strings.Join(strings.FieldsFunc(catalogrow.CleanTitle(name), func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || unicode.IsSpace(r)
	}), " ")
}

type Ref struct {
	Provider, Namespace, Value string
}

type Owners map[int64]bool

// Catalog contains only owners whose names or external IDs were looked up in
// the indexed catalog. Final release checks still run against the kind's rules.
type Catalog struct {
	names map[string]Owners
	refs  map[Ref]int64
}

func (c *Catalog) Owners(names []string, refs []Ref) []int64 {
	found := Owners{}
	for _, title := range names {
		for id := range c.names[Key(title)] {
			found[id] = true
		}
	}
	for _, ref := range refs {
		if id := c.refs[ref]; id != 0 {
			found[id] = true
		}
	}
	ids := make([]int64, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func Lookup(ctx context.Context, db *ent.Client, tv bool, names []string, refs []Ref) (*Catalog, error) {
	result := &Catalog{names: map[string]Owners{}, refs: map[Ref]int64{}}
	wanted, prefixes := map[string]bool{}, map[string]bool{}
	for _, name := range names {
		key := Key(name)
		if key != "" {
			wanted[key] = true
			prefix, _, _ := strings.Cut(key, " ")
			prefixes[prefix] = true
		}
	}
	add := func(name string, id int64) {
		if key := Key(name); wanted[key] {
			if result.names[key] == nil {
				result.names[key] = Owners{}
			}
			result.names[key][id] = true
		}
	}
	for prefix := range prefixes {
		// All keys starting with prefix are below its last rune's successor.
		runes := []rune(prefix)
		runes[len(runes)-1]++
		end := string(runes)
		if tv {
			rows, err := db.Entity.Query().Where(entity.KindEQ(entity.KindSeries),
				entity.CleanTitleGTE(prefix), entity.CleanTitleLT(end)).All(ctx)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				add(row.Title, row.ID)
			}
		} else {
			rows, err := db.Item.Query().Where(item.KindEQ(item.KindMovie),
				item.CleanTitleGTE(prefix), item.CleanTitleLT(end)).All(ctx)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				add(row.Title, row.ID)
			}
		}
		aliases := db.AltTitle.Query().Where(alttitle.CleanTitleGTE(prefix), alttitle.CleanTitleLT(end),
			alttitle.UsageIn(alttitle.UsageParse, alttitle.UsageAll))
		if tv {
			aliases.Where(alttitle.EntityIDNotNil(), alttitle.SourceIn(alttitle.SourceSceneMapping, alttitle.SourceXem, alttitle.SourceUser))
		} else {
			aliases.Where(alttitle.ItemIDNotNil())
		}
		rows, err := aliases.All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if tv {
				add(row.Title, *row.EntityID)
			} else {
				add(row.Title, *row.ItemID)
			}
		}
	}
	unique := map[Ref]bool{}
	var ids []predicate.ExternalID
	for _, ref := range refs {
		if !unique[ref] {
			unique[ref] = true
			ids = append(ids, externalid.And(externalid.ProviderEQ(ref.Provider), externalid.NamespaceEQ(ref.Namespace), externalid.ValueEQ(ref.Value)))
		}
	}
	for batch := range slices.Chunk(ids, 100) {
		rows, err := db.ExternalID.Query().Where(externalid.Or(batch...), externalid.StateEQ(externalid.StateActive)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			id := row.ItemID
			if tv {
				id = row.EntityID
			}
			if id != nil {
				result.refs[Ref{row.Provider, row.Namespace, row.Value}] = *id
			}
		}
	}
	return result, nil
}
