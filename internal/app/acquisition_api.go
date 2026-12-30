package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"

	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

var _ httpapi.IndexerBackend = (*App)(nil)

func (app *App) ListIndexers(ctx context.Context, params gen.ListIndexersParams) (gen.IndexerList, error) {
	return httpapi.ListManagedIndexers(ctx, app.managed, params)
}

func (app *App) GetIndexer(ctx context.Context, id string) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.GetIndexer(ctx, id))
}

func (app *App) CreateIndexer(ctx context.Context, in gen.IndexerCreate) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.CreateIndexer(ctx, httpapi.ManagedIndexerCreate(in)))
}

func (app *App) UpdateIndexer(ctx context.Context, id, tag string, in gen.IndexerUpdate) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.UpdateIndexer(ctx, id, tag, httpapi.ManagedIndexerUpdate(in)))
}

func (app *App) DeleteIndexer(ctx context.Context, id, tag string) error {
	return httpapi.ManagedProblem(app.managed.DeleteIndexer(ctx, id, tag))
}

func (app *App) TestIndexer(ctx context.Context, id string) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.TestIndexer(ctx, id))
}

func (app *App) GetIndexerCaptcha(ctx context.Context, id string) (gen.IndexerCaptcha, error) {
	captcha, err := app.managed.GetIndexerCaptcha(ctx, id)
	return gen.IndexerCaptcha{Image: captcha.Image, ContentType: captcha.ContentType, CreatedAt: captcha.CreatedAt}, httpapi.ManagedProblem(err)
}

func (app *App) SolveIndexerCaptcha(ctx context.Context, id, answer string) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.SolveIndexerCaptcha(ctx, id, answer))
}

func (app *App) ListNativeIndexerDrivers(context.Context) ([]gen.NativeIndexerDriver, error) {
	return httpapi.NativeIndexerDrivers(), nil
}

func (app *App) setupManagedIndexers() {
	if app.outbound == nil {
		app.outbound = settings.New(app.store, app.nodeID)
	}
	app.managed = managed.New(app.store, app.clock, app.auditTransact, app.schedules, app.outbound.Resolve, torrenttransport.Configured)
}

func valueOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}

func (app *App) ListIndexerCatalogue(ctx context.Context, params gen.ListIndexerCatalogueParams) (gen.IndexerCataloguePage, error) {
	return httpapi.ListManagedIndexerCatalogue(ctx, app.managed, params)
}

func (app *App) ListDefinitionFeeds(ctx context.Context) ([]gen.DefinitionFeed, error) {
	feeds, err := app.managed.ListDefinitionFeeds(ctx)
	if err != nil {
		return nil, httpapi.ManagedProblem(err)
	}
	result := make([]gen.DefinitionFeed, 0, len(feeds))
	for _, feed := range feeds {
		result = append(result, httpapi.DefinitionFeedResource(feed))
	}
	return result, nil
}

func (app *App) UpdateDefinitionFeedPin(ctx context.Context, id, tag string, input gen.DefinitionFeedPin) (gen.DefinitionFeed, error) {
	result, err := app.managed.UpdateDefinitionFeedPin(ctx, id, tag, definitions.Pin{Commit: input.Commit, Tree: input.Tree})
	return httpapi.DefinitionFeedResource(result), httpapi.ManagedProblem(err)
}

func (app *App) UpdateDefinitionFeed(ctx context.Context, id, tag string, input gen.DefinitionFeedUpdate) (gen.DefinitionFeed, error) {
	result, err := app.managed.UpdateDefinitionFeed(ctx, id, tag, managed.DefinitionFeedOptions{Enabled: input.Enabled, Follow: input.Follow})
	return httpapi.DefinitionFeedResource(result), httpapi.ManagedProblem(err)
}

func (app *App) RefreshDefinitionFeed(ctx context.Context, id string) (gen.DefinitionFeed, error) {
	result, err := app.managed.RefreshDefinitionFeed(ctx, id)
	return httpapi.DefinitionFeedResource(result), httpapi.ManagedProblem(err)
}

func (app *App) ListIrcDefinitions(ctx context.Context) (gen.IrcDefinitionList, error) {
	result, err := app.managed.ListIrcDefinitions(ctx)
	return httpapi.IRCDefinitionList(result), httpapi.ManagedProblem(err)
}

func (app *App) ListIrcNetworks(ctx context.Context) (gen.IrcNetworkList, error) {
	rows, err := app.managed.ListIrcNetworks(ctx)
	result := gen.IrcNetworkList{Items: []gen.IrcNetwork{}}
	for _, row := range rows {
		result.Items = append(result.Items, httpapi.IRCNetworkResource(row))
	}
	return result, httpapi.ManagedProblem(err)
}

func ircNetworkResponse(row *ent.IrcNetwork, err error) (gen.IrcNetwork, string, error) {
	if err != nil {
		return gen.IrcNetwork{}, "", outboundProblem(httpapi.ManagedProblem(err))
	}
	return httpapi.IRCNetworkResource(row), httpapi.NamingETag(row.Version), nil
}

func (app *App) GetIrcNetwork(ctx context.Context, id string) (gen.IrcNetwork, string, error) {
	return ircNetworkResponse(app.managed.GetIrcNetwork(ctx, id))
}

func (app *App) CreateIrcNetwork(ctx context.Context, in gen.IrcNetworkCreate) (gen.IrcNetwork, string, error) {
	return ircNetworkResponse(app.managed.CreateIrcNetwork(ctx, httpapi.IRCNetworkCreate(in)))
}

func (app *App) UpdateIrcNetwork(ctx context.Context, id, tag string, in gen.IrcNetworkUpdate) (gen.IrcNetwork, string, error) {
	return ircNetworkResponse(app.managed.UpdateIrcNetwork(ctx, id, tag, httpapi.IRCNetworkUpdate(in)))
}

func (app *App) DeleteIrcNetwork(ctx context.Context, id, tag string) error {
	return httpapi.ManagedProblem(app.managed.DeleteIrcNetwork(ctx, id, tag))
}

func (app *App) InjectIndexerAnnounce(ctx context.Context, id string, in gen.IrcAnnounceInject) (gen.IrcAnnounceResult, error) {
	result, err := app.managed.InjectIndexerAnnounce(ctx, id, managed.IRCAnnounceInput{Channel: in.Channel, Lines: in.Lines, DryRun: in.DryRun})
	return httpapi.IRCAnnounceResult(result), httpapi.ManagedProblem(err)
}

var _ httpapi.BacklogBackend = (*App)(nil)

func (app *App) ListBacklogRules(ctx context.Context) (gen.BacklogRuleList, error) {
	rows, err := app.managed.ListBacklogRules(ctx)
	body := gen.BacklogRuleList{Items: make([]gen.BacklogRule, 0, len(rows))}
	for _, row := range rows {
		body.Items = append(body.Items, httpapi.BacklogRuleResource(row))
	}
	return body, httpapi.ManagedBacklogProblem(err)
}

func (app *App) GetBacklogRule(ctx context.Context, id int64) (gen.BacklogRule, error) {
	row, err := app.managed.GetBacklogRule(ctx, id)
	return httpapi.BacklogRuleResource(row), httpapi.ManagedBacklogProblem(err)
}

func (app *App) CreateBacklogRule(ctx context.Context, input gen.BacklogRuleInput) (gen.BacklogRule, error) {
	in, err := httpapi.ManagedBacklogInput(input)
	if err != nil {
		return gen.BacklogRule{}, err
	}
	row, err := app.managed.CreateBacklogRule(ctx, in)
	return httpapi.BacklogRuleResource(row), httpapi.ManagedBacklogProblem(err)
}

func (app *App) ReplaceBacklogRule(ctx context.Context, id int64, ifMatch string, input gen.BacklogRuleInput) (gen.BacklogRule, error) {
	in, err := httpapi.ManagedBacklogInput(input)
	if err != nil {
		return gen.BacklogRule{}, err
	}
	row, err := app.managed.ReplaceBacklogRule(ctx, id, ifMatch, in)
	return httpapi.BacklogRuleResource(row), httpapi.ManagedBacklogProblem(err)
}

func (app *App) DeleteBacklogRule(ctx context.Context, id int64, ifMatch string) error {
	return httpapi.ManagedBacklogProblem(app.managed.DeleteBacklogRule(ctx, id, ifMatch))
}

func (app *App) PreviewBacklogRule(ctx context.Context, input gen.BacklogRuleInput, limit int) (gen.BacklogPreview, error) {
	in, err := httpapi.ManagedBacklogInput(input)
	if err != nil {
		return gen.BacklogPreview{}, err
	}
	result, err := app.managed.PreviewBacklogRule(ctx, in, limit)
	if err != nil {
		return gen.BacklogPreview{}, httpapi.ManagedBacklogProblem(err)
	}
	body := gen.BacklogPreview{Candidates: []gen.BacklogCandidate{}, Total: result.Total, Eligible: result.Eligible}
	ex := result.Excluded
	body.Excluded.Wanted, body.Excluded.Reason, body.Excluded.InFlight = ex.TotalWanted, ex.Reason, ex.InFlight
	body.Excluded.Grace, body.Excluded.Recurrence, body.Excluded.Filter = ex.Grace, ex.Recurrence, ex.Filter
	for _, c := range result.Candidates {
		body.Candidates = append(body.Candidates, gen.BacklogCandidate{Item: wantedItemBody(c.Row), LastSearchedAt: c.LastSearchedAt, Eligible: c.Eligible})
	}
	return body, nil
}

func (app *App) ListSearchQueue(ctx context.Context, params gen.ListSearchQueueParams) (gen.SearchIntentPage, error) {
	return httpapi.SearchQueuePage(ctx, app.managed, params)
}

func (app *App) AcknowledgeSearchRecurrence(ctx context.Context, itemID, slot string) error {
	return httpapi.ManagedProblem(app.managed.AcknowledgeSearchRecurrence(ctx, itemID, slot))
}
