// Package feedmatch resolves the catalog owners a parsed feed title may refer to.
package feedmatch

import (
	"context"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

const AmbiguousTitle = "AmbiguousTitle"

type Ref struct {
	Provider, Namespace, Value string
}

type Catalog struct {
	names map[string][]int64
	years map[int64]int
	refs  map[Ref]int64
}

// Owner prefers explicit IDs, then uses the release year to settle a shared
// title. Multiple surviving owners are ambiguous even if only one is monitored.
func (c *Catalog) Owner(names []string, refs []Ref, year int) (id int64, ambiguous bool) {
	for _, ref := range refs {
		if owner := c.refs[ref]; owner != 0 {
			if owner < 0 || id != 0 && id != owner {
				return 0, true
			}
			id = owner
		}
	}
	if id != 0 {
		return id, false
	}
	for _, name := range names {
		for _, owner := range c.names[titlekey.Key(name)] {
			if year > 0 && c.years[owner] != year {
				continue
			}
			if id != 0 && id != owner {
				return 0, true
			}
			id = owner
		}
	}
	return id, false
}

func Lookup(ctx context.Context, db *ent.Client, tv bool, names []string, refs []Ref) (*Catalog, error) {
	result := &Catalog{names: map[string][]int64{}, years: map[int64]int{}, refs: map[Ref]int64{}}
	wanted := map[string]bool{}
	for _, name := range names {
		if key := titlekey.Key(name); key != "" {
			wanted[key] = true
		}
	}
	if len(wanted) == 0 && len(refs) == 0 {
		return result, nil
	}
	add := func(name string, id int64) {
		if key := titlekey.Key(name); wanted[key] {
			result.names[key] = append(result.names[key], id)
		}
	}
	if tv {
		rows, err := db.Entity.Query().Where(entity.KindEQ(entity.KindSeries)).
			Select(entity.FieldID, entity.FieldTitle, entity.FieldYear).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			result.years[row.ID] = 0
			if row.Year != nil {
				result.years[row.ID] = *row.Year
			}
			add(row.Title, row.ID)
		}
	} else {
		rows, err := db.Item.Query().Where(item.KindEQ(item.KindMovie)).
			Select(item.FieldID, item.FieldTitle, item.FieldReleaseAt).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			result.years[row.ID] = 0
			if row.ReleaseAt != nil {
				result.years[row.ID] = row.ReleaseAt.Year()
			}
			add(row.Title, row.ID)
		}
	}
	aliases := db.AltTitle.Query().Where(alttitle.UsageIn(alttitle.UsageParse, alttitle.UsageAll))
	if tv {
		aliases.Where(alttitle.EntityIDNotNil(), alttitle.SourceIn(alttitle.SourceSceneMapping, alttitle.SourceXem, alttitle.SourceUser)).
			Select(alttitle.FieldEntityID, alttitle.FieldTitle)
	} else {
		aliases.Where(alttitle.ItemIDNotNil()).Select(alttitle.FieldItemID, alttitle.FieldTitle)
	}
	rows, err := aliases.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		id := row.ItemID
		if tv {
			id = row.EntityID
		}
		if _, ok := result.years[*id]; ok {
			add(row.Title, *id)
		}
	}
	unique := map[Ref]bool{}
	var ids []predicate.ExternalID
	for _, ref := range refs {
		if !unique[ref] {
			unique[ref] = true
			values := []string{ref.Value}
			if ref.Provider == "imdb" {
				digits := strings.TrimPrefix(ref.Value, "tt")
				values = append(values, digits, strings.TrimLeft(digits, "0"))
			}
			ids = append(ids, externalid.And(externalid.ProviderEQ(ref.Provider), externalid.NamespaceEQ(ref.Namespace), externalid.ValueIn(values...)))
		}
	}
	for batch := range slices.Chunk(ids, 100) {
		rows, err := db.ExternalID.Query().Where(externalid.Or(batch...), externalid.StateEQ(externalid.StateActive)).
			Select(externalid.FieldProvider, externalid.FieldNamespace, externalid.FieldValue, externalid.FieldItemID, externalid.FieldEntityID).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			id := row.ItemID
			if tv {
				id = row.EntityID
			}
			if id != nil {
				if _, ok := result.years[*id]; ok {
					ref := Ref{row.Provider, row.Namespace, releaseparser.NormalizeExternalID(row.Provider, row.Value)}
					if prior, seen := result.refs[ref]; seen && prior != *id {
						result.refs[ref] = -1
					} else {
						result.refs[ref] = *id
					}
				}
			}
		}
	}
	return result, nil
}
