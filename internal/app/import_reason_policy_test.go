package app

import (
	"testing"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestImportReasonPoliciesRoundTripAndValidate(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		ctx := t.Context()
		current, err := app.GetImportReasonPolicies(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(current.Items) != 0 || len(current.Defaults) != len(importpipeline.Codes()) {
			t.Fatalf("fresh install = %d rows, %d defaults", len(current.Items), len(current.Defaults))
		}
		defaults := map[string]gen.ImportReasonDefault{}
		for _, d := range current.Defaults {
			defaults[d.Code] = d
		}
		// OPN-109, and an overridable code the importers cannot honour.
		if d := defaults["Unparseable"]; d.Class != gen.ImportReasonClass("needs_user") || d.Action != gen.ImportReasonAction("block") {
			t.Errorf("Unparseable default = %+v", d)
		}
		if d := defaults["GrabMismatch"]; d.Class != gen.ImportReasonClass("overridable") || d.Action != gen.ImportReasonAction("block") {
			t.Errorf("GrabMismatch default = %+v", d)
		}
		class := gen.ImportReasonClass("permanent")
		fail := gen.ImportReasonAction("fail")
		explode := gen.ImportReasonAction("explode")
		for name, items := range map[string][]gen.ImportReasonPolicy{
			"unknown code": {{Code: "NotACode", Action: &fail}},
			"no override":  {{Code: "Unparseable"}},
			"bad action":   {{Code: "Unparseable", Action: &explode}},
			"duplicate":    {{Code: "Unparseable", Action: &fail}, {Code: "Unparseable", Class: &class}},
		} {
			if _, err := app.ReplaceImportReasonPolicies(ctx, gen.ImportReasonPoliciesInput{Items: items}); err == nil {
				t.Errorf("%s: accepted", name)
			}
		}
		saved, err := app.ReplaceImportReasonPolicies(ctx, gen.ImportReasonPoliciesInput{Items: []gen.ImportReasonPolicy{
			{Code: "Unparseable", Class: &class}, {Code: "DestinationOccupied", Action: &fail}}})
		if err != nil {
			t.Fatal(err)
		}
		if len(saved.Items) != 2 || saved.Items[0].Code != "DestinationOccupied" || saved.Items[1].Class == nil {
			t.Fatalf("saved = %+v", saved.Items)
		}
		reasons, err := importing.LoadReasonPolicy(ctx, app.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		if reasons.Class(importpipeline.Unparseable) != importpipeline.ClassPermanent ||
			reasons.Action(importpipeline.DestinationOccupied) != importpipeline.ActionFail {
			t.Fatalf("loaded = %+v", reasons.Rows)
		}
		// The download policy's import_blocked reason class follows the rows.
		classify, err := importing.ReasonClassifier(ctx, app.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		if got := classify("library_path_conflict"); got != "needs_user" {
			t.Errorf("library_path_conflict class = %s", got)
		}
		if got := classify("MinimumFreeSpace"); got != "transient" {
			t.Errorf("MinimumFreeSpace class = %s", got)
		}
		if _, err := app.ReplaceImportReasonPolicies(ctx, gen.ImportReasonPoliciesInput{Items: []gen.ImportReasonPolicy{}}); err != nil {
			t.Fatal(err)
		}
		if after, _ := app.GetImportReasonPolicies(ctx); len(after.Items) != 0 {
			t.Errorf("clearing kept %d rows", len(after.Items))
		}
	})
}
