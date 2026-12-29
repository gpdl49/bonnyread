package tmdb

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"os"
	"testing"
)

func TestLiveValidateTMDb(t *testing.T) {
	token := os.Getenv("BONNYREAD_TMDB_API_KEY")
	if os.Getenv("BONNYREAD_TMDB_LIVE") != "1" || token == "" {
		t.Skip("set BONNYREAD_TMDB_LIVE=1 and BONNYREAD_TMDB_API_KEY")
	}
	client, err := New(Config{Credentials: func(context.Context) (string, error) { return token, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Validate(t.Context(), token); err != nil {
		t.Fatal("the configured token was not accepted")
	}
	if err := client.Validate(t.Context(), "invented-rejected-token"); !isAuth(err) {
		t.Fatal("an invented token was not rejected")
	}
}

func isAuth(err error) bool {
	_, ok := errors.AsType[*metadata.AuthError](err)
	return ok
}
