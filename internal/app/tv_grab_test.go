package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestTVGrabAndDownloads(t *testing.T) {
	checkPlatformEngines(t, checkTVGrabAndDownloads)
}

func checkTVGrabAndDownloads(t *testing.T, db store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) {
		config.Database = db
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	h.rotatePeers = true
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	ctx := t.Context()
	app := h.core
	catalog := app.store.Catalog
	tvGroup := f.call(http.MethodPost, "/api/v1/library-groups",
		fmt.Sprintf(`{"name":"TV","rootFolderIds":[%q]}`, tv.MonitoringRootID), f.owner)
	f.expect(tvGroup, http.StatusCreated, "")
	otherRoot, err := libraryroots.DefaultMovieRoot(ctx, catalog)
	if err != nil {
		t.Fatal(err)
	}
	otherGroup := f.call(http.MethodPost, "/api/v1/library-groups",
		fmt.Sprintf(`{"name":"Other","rootFolderIds":[%q]}`, otherRoot.ID), f.owner)
	f.expect(otherGroup, http.StatusCreated, "")
	readGroup := func(wbody []byte) string {
		t.Helper()
		var group struct{ ID string }
		if err := json.Unmarshal(wbody, &group); err != nil || group.ID == "" {
			t.Fatalf("invalid group response: %v", err)
		}
		return group.ID
	}
	scoped := func(name, kind, groupID, role string) *http.Cookie {
		t.Helper()
		_, cookie := f.scopedUser(name, fmt.Sprintf(`{"role":%q,"kinds":[%q],"libraryGroupIds":[%q]}`, role, kind, groupID))
		return cookie
	}
	allowed := scoped("tv-grab-allowed", "tv", readGroup(tvGroup.Body.Bytes()), "manager")
	wrongGroup := scoped("tv-grab-wrong-group", "tv", readGroup(otherGroup.Body.Bytes()), "manager")
	wrongKind := scoped("tv-grab-wrong-kind", "movie", readGroup(tvGroup.Body.Bytes()), "manager")
	readOnly := scoped("tv-grab-read-only", "tv", readGroup(tvGroup.Body.Bytes()), "viewer")
	principal := func(cookie *http.Cookie) access.Principal {
		t.Helper()
		p, err := app.Authenticate(ctx, access.CredentialSession, cookie.Value)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	operator := principal(allowed)

	aired := "2020-02-01"
	series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &aired},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesID := strconv.FormatInt(series.ID, 10)
	seriesPath := "/api/v1/tv/series/" + seriesID
	episodes := decode[gen.TVSeriesDetails](t, f.call(http.MethodGet, seriesPath, "", f.owner)).Seasons[0].Episodes
	slotFor := func(episode gen.TVEpisode) int64 {
		t.Helper()
		f.expect(f.call(http.MethodPut, seriesPath+"/episodes/"+episode.Id+"/monitoring", `{"monitored":true}`, f.owner), http.StatusOK, "")
		episodeID, err := strconv.ParseInt(episode.Id, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if err := catalog.Item.UpdateOneID(episodeID).SetRuntimeMin(42).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		slot, err := catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(episodeID)).OnlyID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return slot
	}
	firstSlot, secondSlot := slotFor(episodes[0]), slotFor(episodes[1])
	const baseURL = "http://indexer.invalid"
	configured, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Synthetic TV", Driver: gen.IndexerDriver("newznab"),
		BaseUrl: baseURL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)})
	if err != nil {
		t.Fatal(err)
	}
	indexerID := configured.Id.String()
	release := func(digit string, episode int, link string) model.Release {
		return model.Release{ID: managed.ManagedResultID(indexerID, strings.Repeat(digit, 64)),
			Title: fmt.Sprintf("Quiet.Harbor.S01E%02d.1080p.WEB-DL.H264-Test", episode), Protocol: model.ProtocolUsenet,
			Accepted: true, SizeBytes: 480_000_000, NZBURL: link}
	}
	valid := release("a", 1, baseURL+"/api?t=get&id=pilot")
	competing := release("b", 1, baseURL+"/api?t=get&id=other")
	foreign := release("c", 2, baseURL+"/api?t=get&id=other")
	badURL := release("d", 1, "http://elsewhere.invalid/api?t=get")
	credentialURL := release("e", 1, baseURL+"/api?t=get&ApiKey="+syntheticIndexerKey)
	rejected := release("f", 1, baseURL+"/api?t=get&id=rejected")
	rejected.Accepted = false
	blocked := release("0", 1, baseURL+"/api?t=get&id=blocked")
	secondAlternative := release("1", 2, baseURL+"/api?t=get&id=alternate")
	torrent := release("2", 1, baseURL+"/api?t=get&id=torrent")
	torrent.Protocol = model.ProtocolTorrent

	seedSearch := func(slot int64, state tvsearch.State, made, expires time.Time, releases ...model.Release) string {
		t.Helper()
		id := uuid.NewString()
		if err := catalog.TVSearch.Create().SetID(id).SetItemSlotID(slot).SetState(state).SetCreatedAt(made).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if err := catalog.IndexerSearch.Create().SetSearchID(id).SetIndexerID(indexerID).SetExpiresAt(expires).
			SetReleases(releases).SetOutcome(acquisition.Outcome{Outcome: "ok", Count: len(releases)}).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := time.Now().UTC()
	searchID := seedSearch(firstSlot, tvsearch.StateSucceeded, now, now.Add(time.Hour), valid, competing, badURL, credentialURL, rejected, blocked, torrent)
	secondSearchID := seedSearch(secondSlot, tvsearch.StateSucceeded, now, now.Add(time.Hour), foreign, secondAlternative)
	staleSearchID := seedSearch(firstSlot, tvsearch.StateSucceeded, now.Add(-2*time.Hour), now.Add(-time.Hour), valid)
	staleResultsID := seedSearch(firstSlot, tvsearch.StateSucceeded, now, now.Add(-time.Minute), valid)
	queuedSearchID := seedSearch(firstSlot, tvsearch.StateQueued, now, now.Add(time.Hour), valid)
	if err := catalog.Blocklist.Create().SetProtocol("usenet").SetIndexerID(indexerID).SetReleaseKey(strings.Repeat("0", 64)).
		SetTitle(blocked.Title).SetReason("synthetic_failure").Exec(ctx); err != nil {
		t.Fatal(err)
	}

	// Grab is exercised through the application dispatch until its worker can
	// be exposed. Downloads, job lookup and the hidden route use real HTTP.
	grab := func(p access.Principal, search, result, key string) (httpapi.Reply, error) {
		return app.Execute(httpapi.WithPrincipal(ctx, p), httpapi.Call{
			Operation: "grabTVRelease", SearchID: search, ResultID: result, IdempotencyKey: key, RequestHash: search + "/" + result,
		})
	}
	wantProblem := func(err error, status int, code string) {
		t.Helper()
		var p *httpapi.Problem
		if !errors.As(err, &p) || p.Status != status || p.Code != code {
			t.Fatalf("got %v, want %d %s", err, status, code)
		}
	}
	for _, tc := range []struct {
		search, result, code string
		status               int
	}{
		{searchID, foreign.ID, "not_found", 404},
		{searchID, "fixture-result", "not_found", 404},
		{staleSearchID, valid.ID, "search_expired", 422},
		{staleResultsID, valid.ID, "search_expired", 422},
		{queuedSearchID, valid.ID, "conflict", 409},
		{searchID, torrent.ID, "protocol_unsupported", 409},
		{searchID, badURL.ID, "invalid_release_url", 422},
		{searchID, credentialURL.ID, "invalid_release_url", 422},
		{searchID, rejected.ID, "release_rejected", 422},
		{searchID, blocked.ID, "release_blocklisted", 422},
	} {
		_, err := grab(operator, tc.search, tc.result, uuid.NewString())
		wantProblem(err, tc.status, tc.code)
	}
	placement, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(firstSlot)).QueryTitleSlot().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	profile := placement.QualityProfileID
	if err := catalog.QualityProfile.UpdateOneID(profile).SetMinCfScore(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = grab(operator, searchID, valid.ID, "before-profile-restore")
	wantProblem(err, 422, "release_rejected")
	if err := catalog.QualityProfile.UpdateOneID(profile).SetMinCfScore(0).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if count, err := catalog.Download.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("refused grabs created %d downloads: %v", count, err)
	}
	// Force a failure after the queue insert. The claim, enqueue and future
	// replay must remain in the same transaction.
	publish := app.store.OnPublish
	publishErr := errors.New("synthetic queue event failure")
	app.store.OnPublish = func(ctx context.Context, tx *store.Tx, event *ent.Event) error {
		if err := publish(ctx, tx, event); err != nil {
			return err
		}
		if event.Type == contract.Grabbed {
			return publishErr
		}
		return nil
	}
	_, err = grab(operator, searchID, valid.ID, "same-request")
	app.store.OnPublish = publish
	if !errors.Is(err, publishErr) {
		t.Fatalf("grab did not return the enqueue failure: %v", err)
	}
	if count, err := catalog.Download.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("failed handoff left %d download claims: %v", count, err)
	}
	wantTVNotifications(t, app, "")
	type outcome struct {
		reply httpapi.Reply
		err   error
	}
	concurrent := func(search, result, key string, ready <-chan struct{}, out chan<- outcome) {
		<-ready
		reply, err := grab(operator, search, result, key)
		out <- outcome{reply, err}
	}
	ready, out := make(chan struct{}), make(chan outcome, 2)
	go concurrent(searchID, valid.ID, "same-request", ready, out)
	go concurrent(searchID, valid.ID, "same-request", ready, out)
	close(ready)
	a, b := <-out, <-out
	if a.err != nil || b.err != nil || a.reply.Status != 202 || b.reply.Status != 202 ||
		a.reply.Location == "" || a.reply.Location != b.reply.Location || a.reply.Replayed == b.reply.Replayed {
		t.Fatalf("concurrent replay = %+v %+v", a, b)
	}
	jobPath := a.reply.Location
	var accepted gen.Job
	if err := json.Unmarshal(a.reply.Body, &accepted); err != nil || accepted.Target.Type != "tv_download" || accepted.Type != workflow.TVSubmitAction {
		t.Fatalf("unexpected accepted job: %+v (%v)", accepted, err)
	}
	duplicate, err := grab(operator, searchID, valid.ID, "new-key-same-release")
	if err != nil || duplicate.Location != jobPath || duplicate.Replayed {
		t.Fatalf("same selection did not reuse the existing job: %+v %v", duplicate, err)
	}
	_, err = grab(operator, searchID, competing.ID, "distinct-release")
	wantProblem(err, 409, "conflict")
	_, err = grab(operator, searchID, competing.ID, "same-request")
	wantProblem(err, 422, "idempotency_key_reused")
	for _, denied := range []*http.Cookie{wrongGroup, wrongKind} {
		_, err := grab(principal(denied), searchID, valid.ID, "same-request")
		wantProblem(err, 404, "not_found")
		// The scoped Manager can read the job with system:read:jobs.
		// The scope restriction on the initiating grab still applies.
		status := f.call(http.MethodGet, jobPath, "", denied)
		f.expect(status, http.StatusOK, "")
		if job := decode[gen.Job](t, status); job.Id != accepted.Id || job.CanCancel == nil || *job.CanCancel {
			t.Fatalf("system jobs reader received unexpected access: %+v", job)
		}
	}
	_, err = grab(principal(readOnly), searchID, valid.ID, "same-request")
	wantProblem(err, 403, "forbidden")
	f.expect(f.call(http.MethodGet, jobPath, "", allowed), http.StatusOK, "")
	grabPath := "/api/v1/tv/searches/" + searchID + "/results/" + valid.ID + "/grab"
	repeated := f.call(http.MethodPost, grabPath, "", allowed)
	f.expect(repeated, http.StatusAccepted, "")
	if repeated.Header().Get("Location") != jobPath || repeated.Header().Get("Idempotent-Replayed") != "false" {
		t.Fatalf("grab over HTTP returned %v", repeated.Header())
	}
	f.expect(f.call(http.MethodPost, grabPath, "", readOnly), http.StatusForbidden, "forbidden")
	f.expect(f.call(http.MethodPost, grabPath, "", wrongGroup), http.StatusNotFound, "not_found")

	jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((workflow.Args{}).Kind()).Where(
		`args ->> 'action' = @action`, river.NamedArgs{"action": workflow.TVSubmitAction}))
	if err != nil || len(jobs.Jobs) != 1 {
		t.Fatalf("unexpected queued job count: %+v, %v", jobs, err)
	}
	var args workflow.Args
	err = json.Unmarshal(jobs.Jobs[0].EncodedArgs, &args)
	if err != nil || args.Action != workflow.TVSubmitAction || args.Target != accepted.Target.Id || args.ItemID != 0 ||
		args.Requester != operator.UserID || args.Owner != app.server.OwnerName {
		t.Fatalf("incorrect job handoff: %+v %v", args, err)
	}
	row, err := catalog.Download.Get(ctx, args.Target)
	if err != nil || row.ReleaseID != valid.ID || valueOf(row.IndexerID) != indexerID || row.NzbURL != valid.NZBURL || row.Phase != download.PhaseSubmitting {
		t.Fatalf("download claim does not match the selected release: %v", err)
	}
	routes := wantTVNotifications(t, app, row.NzbURL, contract.Grabbed)
	grabbed := routes[contract.Grabbed]
	if grabbed.Event.Subject != (contract.Subject{Kind: "tv", ID: episodes[0].Id, Slot: tv.MonitoringSlotID}) ||
		grabbed.Event.Actor != (contract.Actor{Type: "user", ID: operator.UserID}) || grabbed.Source.OwnerID != operator.UserID {
		t.Fatalf("incorrect grab identity: %+v %+v", grabbed.Event.Subject, grabbed.Event.Actor)
	}
	kind, _ := contract.Lookup(contract.Grabbed)
	for _, tc := range []struct {
		user string
		want bool
	}{
		{operator.UserID, true},
		{principal(wrongGroup).UserID, false},
		{principal(wrongKind).UserID, false},
	} {
		got, err := app.notificationAudience().CanReceive(ctx, catalog, tc.user, kind, grabbed.Source)
		if err != nil || got != tc.want {
			t.Errorf("notification audience = %t, %v, want %t", got, err, tc.want)
		}
	}

	const source = "downloader/private-source.mkv"
	const destination = "shows/private-library.mkv"
	digest := strings.Repeat("9", 64)
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		claimed, err := tvcatalog.ClaimTVAddIntent(ctx, tx, row.ID, row.Version)
		if err != nil {
			return err
		}
		_, _, err = tvcatalog.RecordTVObservation(ctx, tx, claimed.ID, claimed.Version, store.TVObservation{
			Phase: download.PhaseImporting, Detail: "ready", ClientID: "client-1", HeldClientID: "held-2",
			Journal: &store.TVImportJournal{RootFolderID: tv.MonitoringRootID, SourcePath: source, LibraryPath: destination, SHA256: digest, SizeBytes: 42},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	ready = make(chan struct{})
	go concurrent(secondSearchID, foreign.ID, "second-episode", ready, out)
	go concurrent(secondSearchID, secondAlternative.ID, "second-episode-alternative", ready, out)
	close(ready)
	winner, loser := <-out, <-out
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.reply.Status != 202 {
		t.Fatalf("no competing grab claimed the second episode: %v", winner.err)
	}
	wantProblem(loser.err, 409, "conflict")

	firstPage := f.call(http.MethodGet, "/api/v1/tv/downloads?limit=1", "", readOnly)
	f.expect(firstPage, http.StatusOK, "")
	page := decode[gen.TVDownloads](t, firstPage)
	if len(page.Items) != 1 || page.Items[0].Id.String() != row.ID || page.Items[0].SeriesId != seriesID ||
		page.Items[0].EpisodeId != episodes[0].Id || page.Items[0].Phase != gen.TVDownloadPhase(download.PhaseImporting) ||
		valueOf(page.Items[0].ClientId) != "client-1" || valueOf(page.Items[0].HeldClientId) != "held-2" {
		t.Fatalf("unexpected TV download response: %s", firstPage.Body)
	}
	for _, field := range []string{baseURL, syntheticIndexerKey, valid.ID, indexerID, source, destination, digest, tv.MonitoringRootID,
		"itemSlotId", "sizeBytes", "addIntent"} {
		if strings.Contains(firstPage.Body.String(), field) {
			t.Fatal("TV activity leaked a private download field")
		}
	}
	cursor, err := page.NextCursor.Get()
	if err != nil || cursor == "" {
		t.Fatalf("missing TV download cursor: %v", err)
	}
	next := f.call(http.MethodGet, "/api/v1/tv/downloads?cursor="+url.QueryEscape(cursor), "", wrongGroup)
	f.expect(next, http.StatusOK, "")
	last := decode[gen.TVDownloads](t, next)
	if len(last.Items) != 1 || last.Items[0].EpisodeId != episodes[1].Id || !last.NextCursor.IsNull() {
		t.Fatalf("unexpected second TV download page: %s", next.Body)
	}
	empty := decode[gen.TVDownloads](t, f.call(http.MethodGet, "/api/v1/tv/downloads", "", wrongKind))
	if len(empty.Items) != 0 || !empty.NextCursor.IsNull() {
		t.Fatalf("movie-scoped activity could see TV activity: %+v", empty)
	}
	f.expect(f.call(http.MethodGet, "/api/v1/activity?cursor="+url.QueryEscape(cursor), "", f.owner), http.StatusBadRequest, "cursor_mismatch")
	f.expect(f.call(http.MethodGet, "/api/v1/tv/downloads?cursor=invalid", "", allowed), http.StatusBadRequest, "cursor_mismatch")
	if count, err := catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(searchID)).Count(ctx); err != nil || count != 1 {
		t.Fatalf("grabs changed the stored search results: %d %v", count, err)
	}
}
