package credentials

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
)

// validation runs inside conformance, so it covers SQLite and PostgreSQL.
// It leaves no TVDB rows behind.
func validation(t *testing.T, catalog *store.Store) {
	ctx := t.Context()
	client := catalog.Catalog
	resolver := newResolver(catalog, projectKey)
	at := time.Date(2026, 12, 17, 9, 30, 15, 0, time.UTC)
	expect := func(want Validation, wantAt *time.Time) {
		t.Helper()
		status, err := resolver.Status(ctx, projectkeys.TVDB)
		if err != nil {
			t.Fatal(err)
		}
		if status.Validation != want || (wantAt == nil) != (status.LastValidatedAt == nil) ||
			(wantAt != nil && !status.LastValidatedAt.Equal(*wantAt)) {
			t.Fatalf("validation = %s at %v, want %s at %v", status.Validation, status.LastValidatedAt, want, wantAt)
		}
	}

	// The project key is never stored, so its verdict gets a status-only row.
	expect(ValidationUnknown, nil)
	if ok, err := RecordValidation(ctx, client, projectkeys.TVDB, OriginProject, projectKey, ValidationValid, at); err != nil || !ok {
		t.Fatalf("record project = %t, %v", ok, err)
	}
	expect(ValidationValid, &at)
	row := client.Credential.Query().Where(credential.SourceEQ("tvdb"), credential.OriginEQ(credential.OriginProject),
		credential.KindEQ(credential.KindAPIKey)).OnlyX(ctx)
	if row.Secret != "" {
		t.Fatal("the project key was stored")
	}
	later := at.Add(time.Hour)
	if _, err := RecordValidation(ctx, client, projectkeys.TVDB, OriginProject, projectKey, ValidationInvalid, later); err != nil {
		t.Fatal(err)
	}
	expect(ValidationInvalid, &later)
	if status, _ := resolver.Status(ctx, projectkeys.TVDB); status.UserKey || status.Origin != OriginProject {
		t.Fatal("status-only row counted as a user key")
	}

	// A user key has its own verdict; the project verdict is kept.
	if err := SetUser(ctx, client, projectkeys.TVDB, KindAPIKey, userKey); err != nil {
		t.Fatal(err)
	}
	expect(ValidationUnknown, nil)
	if ok, err := RecordValidation(ctx, client, projectkeys.TVDB, OriginUser, userKey, ValidationInvalid, at); err != nil || !ok {
		t.Fatalf("record user = %t, %v", ok, err)
	}
	expect(ValidationInvalid, &at)
	// A verdict for a key that was replaced meanwhile is not recorded.
	if ok, err := RecordValidation(ctx, client, projectkeys.TVDB, OriginUser, "synthetic-replaced-key", ValidationValid, later); err != nil || ok {
		t.Fatalf("stale verdict recorded = %t, %v", ok, err)
	}
	expect(ValidationInvalid, &at)
	// Changing the PIN or the key resets every stored verdict for the source.
	if err := SetUser(ctx, client, projectkeys.TVDB, KindPIN, userPIN); err != nil {
		t.Fatal(err)
	}
	expect(ValidationUnknown, nil)
	if _, err := RecordValidation(ctx, client, projectkeys.TVDB, OriginUser, userKey, ValidationValid, later); err != nil {
		t.Fatal(err)
	}
	expect(ValidationValid, &later)
	if _, err := DeleteUser(ctx, client, projectkeys.TVDB, KindAPIKey); err != nil {
		t.Fatal(err)
	}
	expect(ValidationUnknown, nil) // project row was reset by the PIN change
	if _, err := DeleteUser(ctx, client, projectkeys.TVDB, KindPIN); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []struct {
		source  projectkeys.Source
		origin  Origin
		verdict Validation
		want    error
	}{
		{source: "stashdb", origin: OriginUser, verdict: ValidationValid, want: ErrUnknownSource},
		{source: projectkeys.TVDB, origin: OriginNone, verdict: ValidationValid, want: ErrNoCredential},
		{source: projectkeys.TVDB, origin: OriginUser, verdict: ValidationUnknown},
	} {
		_, err := RecordValidation(ctx, client, bad.source, bad.origin, userKey, bad.verdict, at)
		if err == nil || (bad.want != nil && !errors.Is(err, bad.want)) {
			t.Fatalf("RecordValidation(%s, %q, %s) = %v", bad.source, bad.origin, bad.verdict, err)
		}
	}
	if _, err := client.Credential.Delete().Where(credential.SourceEQ("tvdb")).Exec(ctx); err != nil {
		t.Fatal(err)
	}
}
