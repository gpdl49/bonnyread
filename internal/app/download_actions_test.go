package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

func TestImportRunningReturnsJobListError(t *testing.T) {
	app := openTestApp(t, indexerTestConfig(t))
	ctx := t.Context()
	tx, err := app.store.State.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	running, err := app.importRunning(ctx, &store.Tx{SQL: tx}, "download")
	if running || !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("importRunning = %t, %v, want false and sql.ErrTxDone", running, err)
	}
}

// act runs one user action on the harness's Download as an owner, retrying a
// version that a running poll moved.
func (s *seedingHarness) act(call httpapi.Call) error {
	s.t.Helper()
	ctx := httpapi.WithPrincipal(s.ctx, access.Principal{UserID: "owner", Grants: []string{"*"}, CredentialKind: access.CredentialSession, CredentialID: "test"})
	call.DownloadID = s.id
	for {
		call.Version = s.row().Version
		_, err := s.app.Execute(ctx, call)
		var refused *httpapi.Problem
		if !errors.As(err, &refused) || refused.Status != http.StatusPreconditionFailed {
			return err
		}
	}
}

// downloading writes part of a payload and waits until the torrent is in the
// client and observed.
func (s *seedingHarness) downloading() string {
	s.t.Helper()
	s.waitFor(func(row *ent.Download) bool {
		return row.Phase == download.PhaseDownloading && row.ClientID != "" && row.TorrentObservation != nil
	})
	payload := filepath.Join(s.fake.LastAdd().SavePath, "movie.mp4")
	if err := os.MkdirAll(filepath.Dir(payload), 0700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(payload, []byte("partial payload"), 0600); err != nil {
		s.t.Fatal(err)
	}
	return payload
}

func (s *seedingHarness) redownloads() int {
	s.t.Helper()
	count, err := s.app.store.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).Count(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	return count
}

func (s *seedingHarness) blocklisted() int {
	s.t.Helper()
	count, err := s.app.store.Catalog.Blocklist.Query().Count(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	return count
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	var refused *httpapi.Problem
	if !errors.As(err, &refused) || refused.Status != status {
		t.Fatalf("error = %v, want status %d", err, status)
	}
}

func TestUserFailTorrent(t *testing.T) {
	for _, private := range []bool{false, true} {
		for _, asked := range []bool{false, true} {
			t.Run(fmt.Sprintf("private=%t asked=%t", private, asked), func(t *testing.T) {
				s := newSeedingHarness(t, nil, &private, nil)
				payload := s.downloading()
				if err := s.act(httpapi.Call{Operation: "failDownload", Blocklist: asked, Search: asked}); err != nil {
					t.Fatal(err)
				}
				row := s.row()
				if row.Phase != download.PhaseFailed || row.Detail != downloads.DetailUserFailed {
					t.Fatalf("download = %s/%s", row.Phase, row.Detail)
				}
				want := 0
				if asked {
					want = 1
				}
				if got := s.blocklisted(); got != want {
					t.Errorf("blocklist entries = %d, want %d", got, want)
				}
				if got := s.redownloads(); got != want {
					t.Errorf("redownload intents = %d, want %d", got, want)
				}
				if private {
					if row.Retention != download.RetentionSeeding || row.Removal != nil {
						t.Errorf("private torrent: retention %s removal %v, want kept", row.Retention, row.Removal)
					}
				} else {
					s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved && row.DataDeleted })
					if _, err := os.Stat(payload); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("payload stat = %v, want removed", err)
					}
				}
				wantStatus(t, s.act(httpapi.Call{Operation: "ignoreDownload"}), http.StatusConflict)
				wantStatus(t, s.act(httpapi.Call{Operation: "removeDownload"}), http.StatusConflict)
				wantStatus(t, s.act(httpapi.Call{Operation: "failDownload"}), http.StatusConflict)
			})
		}
	}
}

func TestUserRemoveTorrent(t *testing.T) {
	for _, deleteData := range []bool{false, true} {
		t.Run(fmt.Sprintf("deleteData=%t", deleteData), func(t *testing.T) {
			private := true
			s := newSeedingHarness(t, nil, &private, nil)
			payload := s.downloading()
			if err := s.act(httpapi.Call{Operation: "removeDownload", DeleteData: deleteData}); err != nil {
				t.Fatal(err)
			}
			row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
			if row.Phase != download.PhaseAbandoned || row.Detail != downloads.DetailUserRemoved || row.DataDeleted != deleteData {
				t.Fatalf("download = %s/%s data deleted %t", row.Phase, row.Detail, row.DataDeleted)
			}
			if _, err := os.Stat(payload); errors.Is(err, os.ErrNotExist) != deleteData {
				t.Errorf("payload stat = %v, deleteData %t", err, deleteData)
			}
			if s.blocklisted() != 0 || s.redownloads() != 0 {
				t.Error("remove blocklisted or searched")
			}
		})
	}
}

func TestUserIgnoreTorrentKeepsSeeding(t *testing.T) {
	private := false
	s := newSeedingHarness(t, nil, &private, nil)
	payload := s.downloading()
	stale := s.row()
	ctx := httpapi.WithPrincipal(s.ctx, access.Principal{UserID: "owner", Grants: []string{"*"}, CredentialKind: access.CredentialSession, CredentialID: "test"})
	_, err := s.app.Execute(ctx, httpapi.Call{Operation: "ignoreDownload", DownloadID: s.id, Version: stale.Version + 100})
	wantStatus(t, err, http.StatusPreconditionFailed)
	if err := s.act(httpapi.Call{Operation: "ignoreDownload"}); err != nil {
		t.Fatal(err)
	}
	// The seeding manager owns it and observes it without removing it.
	before := s.row()
	s.fake.SetSeeding(0.25, 60)
	row := s.waitFor(func(row *ent.Download) bool {
		return row.TorrentObservation != nil && row.TorrentObservation.SeedingSeconds == 60
	})
	if before.Phase != download.PhaseAbandoned || row.Detail != downloads.DetailUserIgnored || row.Retention != download.RetentionSeeding || row.Removal != nil {
		t.Fatalf("download = %s/%s retention %s removal %v", row.Phase, row.Detail, row.Retention, row.Removal)
	}
	if _, err := os.Stat(payload); err != nil {
		t.Errorf("payload: %v", err)
	}
}

// deletes are the NZBFast delete requests the fixture received.
func (f *tvWorkerFixture) deletes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, request := range f.requests {
		if len(request) > 7 && request[:7] == "delete:" {
			out = append(out, request)
		}
	}
	return out
}

func (f *tvWorkerFixture) wantDeletes(want ...string) {
	f.Helper()
	if got := f.deletes(); fmt.Sprint(got) != fmt.Sprint(want) {
		f.Fatalf("NZBFast deletes = %v, want %v", got, want)
	}
}

// cleanups returns the pending client_cleanup jobs.
func (f *tvWorkerFixture) cleanups() (count int) {
	for _, job := range f.pending() {
		var args workflow.Args
		f.must(json.Unmarshal(job.EncodedArgs, &args))
		if args.Action == downloads.ClientCleanupAction {
			count++
		}
	}
	return count
}

func TestNZBFastRemovedAfterImport(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep=%t", keep), func(t *testing.T) {
			f, _, _ := journaledTVFixture(t, store.DatabaseConfig{})
			f.app.keepCompleted = keep
			f.run(workflow.TVImportAction)
			f.want(download.PhaseImported, "library_file_recorded")
			if keep {
				if f.cleanups() != 0 {
					t.Fatal("cleanup planned although remove_completed is off")
				}
				return
			}
			f.run(downloads.ClientCleanupAction)
			f.wantDeletes("delete:history:NZB-tv:1")
			row := f.app.store.Catalog.Download.GetX(f.Context(), f.row.ID)
			if row.Retention != download.RetentionRemoved || !row.DataDeleted {
				t.Fatalf("retention %s data deleted %t", row.Retention, row.DataDeleted)
			}
			if _, err := os.Stat(f.destination(row)); err != nil {
				t.Fatalf("library file: %v", err)
			}
		})
	}
}

func TestNZBFastKeepsDataWithoutVerifiedImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f, _, _ := journaledTVFixture(t, db)
		f.run(workflow.TVImportAction)
		row := f.want(download.PhaseImported, "library_file_recorded")
		f.must(os.Remove(f.destination(row)))
		f.run(downloads.ClientCleanupAction)
		f.wantDeletes("delete:history:NZB-tv:0")
		row = f.app.store.Catalog.Download.GetX(f.Context(), f.row.ID)
		if row.DataDeleted || row.RetentionDetail != downloads.RetentionKeptUnverified {
			t.Fatalf("data deleted %t detail %s", row.DataDeleted, row.RetentionDetail)
		}
	})
}

func TestNZBFastRemovedAfterFailure(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep=%t", keep), func(t *testing.T) {
			f := newTVWorkerFixture(t, store.DatabaseConfig{})
			f.app.keepFailed = keep
			f.run(workflow.TVSubmitAction)
			// An interactive grab, so no redownload is queued.
			f.historyStatus = "Failed"
			f.finish("")
			observing := f.start(workflow.TVObserveAction)
			observing.job.Args.Requester = "owner"
			f.must(f.work(observing))
			f.want(download.PhaseFailed, "native_failed")
			if keep {
				if f.cleanups() != 0 {
					t.Fatal("cleanup planned although remove_failed is off")
				}
				return
			}
			f.run(downloads.ClientCleanupAction)
			f.wantDeletes("delete:history:NZB-tv:1")
			if row := f.app.store.Catalog.Download.GetX(f.Context(), f.row.ID); row.Retention != download.RetentionRemoved {
				t.Fatalf("retention %s", row.Retention)
			}
		})
	}
}

func TestUserActionsOnTVUsenetDownload(t *testing.T) {
	for _, test := range []struct {
		action, body, detail string
		phase                download.Phase
		delete               string
	}{
		{"fail", `,"blocklist":true,"search":false`, downloads.DetailUserFailed, download.PhaseFailed, "delete:queue:NZB-tv:1"},
		{"remove", `,"deleteData":false`, downloads.DetailUserRemoved, download.PhaseAbandoned, "delete:queue:NZB-tv:0"},
		{"remove", `,"deleteData":true`, downloads.DetailUserRemoved, download.PhaseAbandoned, "delete:queue:NZB-tv:1"},
		{"ignore", ``, downloads.DetailUserIgnored, download.PhaseAbandoned, ""},
	} {
		t.Run(test.action+test.body, func(t *testing.T) {
			f := newTVWorkerFixture(t, store.DatabaseConfig{})
			f.run(workflow.TVSubmitAction)
			web := f.http()
			route := "/api/v1/downloads/" + f.row.ID + "/" + test.action
			row := f.app.store.Catalog.Download.GetX(context.Background(), f.row.ID)
			body := fmt.Sprintf(`{"version":%d%s}`, row.Version, test.body)
			_, viewer := web.scopedUser("viewer-"+test.action, `{"role":"viewer","kinds":["tv"]}`)
			web.expect(web.call(http.MethodPost, route, body, viewer), http.StatusForbidden, "forbidden")
			web.expect(web.call(http.MethodPost, route, body, web.owner), http.StatusOK, "")
			f.want(test.phase, test.detail)
			web.expect(web.call(http.MethodPost, route, body, web.owner), http.StatusConflict, "conflict")
			row = f.app.store.Catalog.Download.GetX(context.Background(), f.row.ID)
			if test.delete == "" {
				if f.cleanups() != 0 || row.Retention != download.RetentionActive {
					t.Fatalf("ignored download: retention %s", row.Retention)
				}
				f.wantDeletes()
				return
			}
			f.run(downloads.ClientCleanupAction)
			f.wantDeletes(test.delete)
			if row = f.app.store.Catalog.Download.GetX(context.Background(), f.row.ID); row.Retention != download.RetentionRemoved {
				t.Fatalf("retention %s", row.Retention)
			}
		})
	}
}
