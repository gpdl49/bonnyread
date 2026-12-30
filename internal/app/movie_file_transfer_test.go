package app

import (
	"encoding/json"
	"net/http"
	"testing"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestMonitoredMovieFileTransfer(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			h := openIdentityApp(t, func(config *Config) {
				if engine == "postgres" {
					config.Database = store.PostgreSQL(storetest.PostgresDSN(t))
				}
			})
			owner := cookieCredential(h.login())
			db := h.core.store
			ctx := t.Context()
			movie := newTestMovie(t, db, moviecatalog.MovieInput{Title: "Transfer Methods", Year: 2024})
			if !movie.Monitored {
				t.Fatal("fixture movie is not monitored")
			}
			want := map[string]catalogfile.Transfer{
				"Transfer Methods/Existing.mkv": catalogfile.TransferInPlace,
				"Transfer Methods/Renamed.mkv":  catalogfile.TransferRename,
				"Transfer Methods/Reflink.mkv":  catalogfile.TransferReflink,
				"Transfer Methods/Hardlink.mkv": catalogfile.TransferHardlink,
				"Transfer Methods/Copied.mkv":   catalogfile.TransferCopy,
				"Transfer Methods/Legacy.mkv":   "",
			}
			if err := db.Transact(ctx, func(tx *store.Tx) error {
				for path, method := range want {
					if _, err := moviecatalog.AddMovieFile(ctx, tx, movie.ID, moviecatalog.MovieFileInput{
						RootID: "library", Path: path, SizeBytes: 100, Source: catalogfile.SourceImport, Transfer: method,
					}); err != nil {
						return err
					}
				}
				_, err := moviecatalog.MovieFilesChanged(ctx, tx, movie.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			reply := h.send(http.MethodGet, "/api/v1/items", "", owner)
			h.expect(reply, http.StatusOK, "")
			body := decode[struct {
				Items []struct {
					ID    string
					Files []struct {
						Path     string
						Transfer json.RawMessage
					}
				}
			}](t, reply)
			for _, item := range body.Items {
				if item.ID != movie.APIID() {
					continue
				}
				if len(item.Files) != len(want) {
					t.Fatalf("movie has %d files, want %d", len(item.Files), len(want))
				}
				for _, file := range item.Files {
					method, ok := want[file.Path]
					if !ok {
						t.Fatalf("unexpected file %q", file.Path)
					}
					delete(want, file.Path)
					if method == "" {
						if file.Transfer != nil {
							t.Errorf("%q transfer = %s, want omitted", file.Path, file.Transfer)
						}
						continue
					}
					var got catalogfile.Transfer
					if err := json.Unmarshal(file.Transfer, &got); err != nil || got != method {
						t.Errorf("%q transfer = %s, want %q", file.Path, file.Transfer, method)
					}
				}
				return
			}
			t.Fatal("monitored movie missing from the response")
		})
	}
}
