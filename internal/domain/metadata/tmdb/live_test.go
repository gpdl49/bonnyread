package tmdb

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func TestLiveTMDb(t *testing.T) {
	if os.Getenv("BONNYREAD_TMDB_LIVE") != "1" || os.Getenv("BONNYREAD_TMDB_API_KEY") == "" {
		t.Skip("TMDb live smoke test is opt-in and requires a read access token")
	}
	client, err := New(Config{
		Credentials: func(context.Context) (string, error) {
			return os.Getenv("BONNYREAD_TMDB_API_KEY"), nil
		},
	})
	if err != nil {
		t.Fatal("could not configure TMDb client")
	}
	t.Cleanup(client.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	page, err := client.SearchMovies(ctx, "The Shawshank Redemption", 1994, 1)
	if err != nil {
		t.Fatalf("TMDb live movie search failed: %v", err)
	}
	if len(page.Results) == 0 || page.Results[0].ID <= 0 || page.Results[0].Title == "" {
		t.Fatal("TMDb movie search is missing identity fields")
	}

	doc, err := client.Fetch(ctx, ref(metadata.Movie, page.Results[0].ID), metadata.FetchOpts{})
	if err != nil {
		t.Fatalf("TMDb live movie fetch failed: %v", err)
	}
	result, ok := doc.(metadata.FetchResult)
	if !ok || result.NotModified {
		t.Fatal("expected a freshly fetched TMDb movie")
	}
	movie, ok := result.Record.(*Movie)
	if !ok || movie.ID != page.Results[0].ID || movie.Title == "" || movie.Runtime <= 0 ||
		len(movie.ReleaseDates.Results) == 0 || movie.ExternalIDs.IMDbID == "" || len(movie.Images.Posters) == 0 {
		t.Fatal("TMDb movie is missing expected detail fields")
	}
}
