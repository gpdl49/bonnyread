package managed

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definition"
)

type CatalogueEntry struct {
	ID, Name, Language, Type   string
	BaseURL, UnsupportedReason string
	ExtraSearchOrigin          string
	Categories                 []int
	RequiredSettings           []engine.Setting
}

type CatalogueFilter struct {
	ID, Name, Language, Type, Kind string
	Category                       int
	Supported                      *bool
	Offset, Limit                  int
}

type CataloguePage struct {
	FeedAvailable, FeedEnabled bool
	Entries                    []CatalogueEntry
	Total                      int
}

type definitionCatalogue struct {
	mu      sync.Mutex
	setID   int64
	entries []CatalogueEntry
}

func (app *Service) ListIndexerCatalogue(ctx context.Context, filter CatalogueFilter) (CataloguePage, error) {
	entries, enabled, err := app.catalogueEntries(ctx)
	page := CataloguePage{FeedAvailable: entries != nil, FeedEnabled: enabled, Entries: []CatalogueEntry{}}
	if err != nil {
		return page, err
	}
	name := strings.ToLower(strings.TrimSpace(filter.Name))
	language := strings.ToLower(strings.TrimSpace(filter.Language))
	for _, entry := range entries {
		tag := strings.ToLower(entry.Language)
		if (filter.ID != "" && entry.ID != filter.ID) || !strings.Contains(strings.ToLower(entry.Name), name) ||
			(language != "" && tag != language && !strings.HasPrefix(tag, language+"-")) ||
			(filter.Type != "" && entry.Type != filter.Type) ||
			(filter.Supported != nil && *filter.Supported != (entry.UnsupportedReason == "")) ||
			(filter.Category != 0 && !slices.Contains(entry.Categories, filter.Category)) ||
			(filter.Kind == "movie" && !slices.Contains(entry.Categories, 2000)) ||
			(filter.Kind == "tv" && !slices.Contains(entry.Categories, 5000)) {
			continue
		}
		if page.Total >= filter.Offset && len(page.Entries) < filter.Limit {
			page.Entries = append(page.Entries, entry)
		}
		page.Total++
	}
	return page, nil
}

func (app *Service) catalogueEntries(ctx context.Context) ([]CatalogueEntry, bool, error) {
	cache := &app.catalogue
	cache.mu.Lock()
	defer cache.mu.Unlock()
	row, err := app.store.Catalog.DefinitionFeed.Get(ctx, definitions.ProwlarrFeed)
	if ent.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !row.Enabled || row.ActiveSetID == nil {
		return nil, row.Enabled, nil
	}
	if cache.entries != nil && cache.setID == *row.ActiveSetID {
		return cache.entries, true, nil
	}
	rows, err := app.store.Catalog.Definition.Query().Where(definition.SetIDEQ(*row.ActiveSetID)).All(ctx)
	if err != nil {
		return nil, true, err
	}
	entries := make([]CatalogueEntry, 0, len(rows))
	for _, row := range rows {
		entry := CatalogueEntry{ID: row.DefID, Name: row.Meta.Name, Language: row.Meta.Language, Type: row.Meta.Type,
			Categories: []int{}, RequiredSettings: []engine.Setting{}}
		if entry.Name == "" {
			entry.Name = entry.ID
		}
		if entry.Type == "semiprivate" {
			entry.Type = "semi-private"
		}
		if row.Meta.Tombstone != nil {
			entry.UnsupportedReason = "the feed has retired this definition"
		} else {
			indexCatalogueDefinition(&entry, row)
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b CatalogueEntry) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
	})
	cache.entries, cache.setID = entries, *row.ActiveSetID
	return entries, true, nil
}

func indexCatalogueDefinition(entry *CatalogueEntry, row *ent.Definition) {
	def, reason := engine.Inspect(row.DefID+".yml", []byte(row.Body))
	entry.UnsupportedReason = reason
	if def == nil {
		return
	}
	for _, category := range def.Caps().Categories {
		entry.Categories = append(entry.Categories, category.ID)
		for _, child := range category.Children {
			entry.Categories = append(entry.Categories, child.ID)
		}
	}
	if !row.Valid && entry.UnsupportedReason == "" {
		entry.UnsupportedReason = "the feed could not validate this definition"
	}
	if entry.UnsupportedReason == "" {
		entry.BaseURL = def.Links[0]
		if origin := def.ExtraSearchOrigin(); origin != nil {
			entry.ExtraSearchOrigin = origin.String()
		}
		entry.RequiredSettings = def.RequiredSettings()
	}
}
