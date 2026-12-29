package health

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCredentialExpiryCheck(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	var asked time.Time
	keys := []ExpiringCredential{
		{ID: "k1", Name: "scraper", Owner: "scraper", ExpiresAt: now.Add(13 * 24 * time.Hour)},
		{ID: "k2", Name: "automation", Owner: "automation", ExpiresAt: now},
	}
	check := CredentialExpiryCheck{Now: func() time.Time { return now }, List: func(_ context.Context, before time.Time) ([]ExpiringCredential, error) {
		asked = before
		return keys, nil
	}}
	issues, err := check.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !asked.Equal(now.Add(DefaultCredentialWarning)) {
		t.Fatalf("window end %v", asked)
	}
	if len(issues) != 2 || issues[0].Code != CodeCredentialExpiring || issues[0].Severity != SeverityWarning ||
		issues[0].Subject != "api_key:k1" || issues[1].Code != CodeCredentialExpired || issues[1].Severity != SeverityError {
		t.Fatalf("issues %+v", issues)
	}
	if issues[0].Args["expiresAt"] != "2026-12-28T12:00:00Z" || issues[0].Args["owner"] != "scraper" {
		t.Fatalf("args %+v", issues[0].Args)
	}
	check.List = func(context.Context, time.Time) ([]ExpiringCredential, error) { return nil, errors.New("down") }
	if _, err := check.Run(t.Context()); err == nil {
		t.Fatal("list error not returned")
	}
	if issues, err := (CredentialExpiryCheck{}).Run(t.Context()); err != nil || issues != nil {
		t.Fatal("check without a list reports nothing")
	}
}
