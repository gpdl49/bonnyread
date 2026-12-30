package app

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// A purge raises one issue with the count and cause; a full refresh resolves it (MET-066, MET-098).
func TestMetadataTermsCheckReportsPurges(t *testing.T) {
	checkPlatformEngines(t, checkMetadataTermsCheckReportsPurges)
}

func checkMetadataTermsCheckReportsPurges(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) { config.Database = database })
	ctx := t.Context()
	db := h.core.store
	check := sources.TermsCheck{Repository: metadatarepo.New(db), Resolver: h.core.Credentials}
	if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("issues before a purge = %+v, %v", issues, err)
	}
	now := time.Now().UTC()
	input := metadatarepo.MetadataDocInput{Source: "tmdb", Kind: "movie", SourceID: "1",
		Doc: json.RawMessage(`{"id":1,"title":"Invented","overview":"Invented"}`), FetchedAt: now.Add(-tmdb.HardMaxAge - time.Hour),
		HardMaxAge: tmdb.HardMaxAge}
	if err := metadatarepo.New(db).PutMetadataDoc(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := tmdb.TMDbTermsSweep(ctx, db, nil, now); err != nil {
		t.Fatal(err)
	}
	issues, err := check.Run(ctx)
	if err != nil || len(issues) != 1 || issues[0].Code != sources.CodeTMDbTermsPurged || issues[0].Args["count"] != 1 ||
		issues[0].Args["cause"] != "source_disabled" {
		t.Fatalf("issues = %+v, %v", issues, err)
	}
	input.FetchedAt = now
	if err := metadatarepo.New(db).PutMetadataDoc(ctx, input); err != nil {
		t.Fatal(err)
	}
	if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("issues after the refresh = %+v, %v", issues, err)
	}
}

func TestTermsPurgeCause(t *testing.T) {
	for want, status := range map[string]credentials.Status{
		"source_disabled": {Origin: credentials.OriginNone},
		"key_revoked":     {Origin: credentials.OriginUser, Validation: credentials.ValidationInvalid},
		"unreachable":     {Origin: credentials.OriginProject},
	} {
		if got := termsPurgeCause(status); got != want {
			t.Errorf("cause(%+v) = %q, want %q", status, got, want)
		}
	}
}
