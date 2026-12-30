package app

import (
	"errors"
	"net/http"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func TestProfilesWithPartialApp(t *testing.T) {
	full := openIdentityApp(t, nil).core
	app := &App{store: full.store, releaseParser: full.releaseParser, auditTransact: full.auditTransact}
	ctx := t.Context()

	if _, err := app.ListProfileDatabases(ctx, gen.ListProfileDatabasesParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ListQualityProfiles(ctx, gen.ListQualityProfilesParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ListMediaSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.profileService().CheckProfileDatabase(ctx, -1); err != nil {
		t.Fatalf("checking a missing database: %v", err)
	}
	_, err := app.CreateCustomFormat(ctx, gen.CustomFormatInput{})
	var refusal *httpapi.Problem
	if !errors.As(err, &refusal) || refusal.Status != http.StatusUnprocessableEntity || refusal.Code != "invalid_custom_format" {
		t.Fatalf("creating an unnamed format: %v", err)
	}

	for _, def := range app.systemSchedules() {
		if def.Key == "system:pcd.defaults" {
			if !def.Disabled {
				t.Fatal("the defaults schedule is enabled on a partial app")
			}
			return
		}
	}
	t.Fatal("the defaults schedule is missing on a partial app")
}
