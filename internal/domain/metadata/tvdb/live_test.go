package tvdb

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func TestLiveTVDB(t *testing.T) {
	if os.Getenv("BONNYREAD_TVDB_LIVE") != "1" || os.Getenv("BONNYREAD_TVDB_API_KEY") == "" {
		t.Skip("TVDB live smoke test is opt-in and requires an API key")
	}
	key := Credentials{APIKey: os.Getenv("BONNYREAD_TVDB_API_KEY")}
	client, err := New(Config{
		Credentials: func(context.Context) (Credentials, error) { return key, nil },
		Tokens:      &MemoryTokenStore{},
	})
	if err != nil {
		t.Fatal("could not configure TVDB client")
	}
	t.Cleanup(client.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// The credential test: a forced login with the key, then one with an
	// invented key, which TheTVDB must reject as an auth failure.
	if err := client.Validate(ctx, key); err != nil {
		t.Fatalf("TVDB rejected or did not answer the credential test: %v", err)
	}
	if _, ok := errors.AsType[*metadata.AuthError](client.Validate(ctx, Credentials{APIKey: "invented-invalid-key-0000"})); !ok {
		t.Fatal("TVDB did not reject an invalid key as an auth failure")
	}

	const seriesID = 121361 // Game of Thrones
	series, err := client.SeriesExtended(ctx, seriesID)
	if err != nil {
		t.Fatalf("TVDB extended series request failed: %v", err)
	}
	if series.ID <= 0 || series.Name == "" {
		t.Fatal("TVDB extended series is missing identity fields")
	}
	page, err := client.EpisodesPage(ctx, seriesID, DefaultOrder, 0)
	if err != nil {
		t.Fatalf("TVDB first episode page request failed: %v", err)
	}
	if page.SeriesID != series.ID || len(page.Episodes) == 0 {
		t.Fatal("TVDB first episode page is missing series or episodes")
	}
	if page.Episodes[0].ID <= 0 || page.Episodes[0].Name == "" {
		t.Fatal("TVDB first episode is missing identity fields")
	}
}
