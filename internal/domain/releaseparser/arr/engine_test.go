package arr

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr/movie"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr/tv"
)

func TestEngineJSON(t *testing.T) {
	var engine releaseparser.Engine = Engine{}
	for _, title := range []string{
		"", "Brass.Orchard.2011.1080p.BluRay.x264-QUAY",
		"Harbor.Signal.S02E03.1080p.WEB-DL.x264-QUAY",
		"YAUQ-462x.LD-BEW.p0801.30E20S.langiS.robraH.mkv",
	} {
		t.Run(title, func(t *testing.T) {
			wantMovie, wantMovieErr := movie.Parse(title)
			gotMovie, gotMovieErr := engine.ParseMovie(title)
			checkJSON(t, gotMovie, gotMovieErr, wantMovie, wantMovieErr)
			wantTV, wantTVErr := tv.Parse(title)
			gotTV, gotTVErr := engine.ParseTV(title)
			checkJSON(t, gotTV, gotTVErr, wantTV, wantTVErr)
		})
	}
}

func checkJSON(t *testing.T, got any, gotErr error, want any, wantErr error) {
	t.Helper()
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("error = %v, want %v", gotErr, wantErr)
	}
	gotBytes, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBytes) != string(wantBytes) {
		t.Fatalf("JSON = %s, want %s", gotBytes, wantBytes)
	}
}

func TestEngineSentinels(t *testing.T) {
	var engine releaseparser.Engine = Engine{}
	sentinels := []error{
		releaseparser.ErrNotParsed, releaseparser.ErrInvalidTVTitle, releaseparser.ErrInvalidMovieTitle,
		releaseparser.ErrTVMatchTimeout, releaseparser.ErrMovieMatchTimeout,
	}
	for i, sentinel := range sentinels {
		for j, candidate := range sentinels {
			if errors.Is(fmt.Errorf("parse: %w", sentinel), candidate) != (i == j) {
				t.Errorf("sentinels %d and %d do not preserve their identities", i, j)
			}
		}
	}
	for _, title := range []string{strings.Repeat("a", 4097), "\xff"} {
		_, movieErr := engine.ParseMovie(title)
		_, tvErr := engine.ParseTV(title)
		if !errors.Is(movieErr, releaseparser.ErrInvalidMovieTitle) || !errors.Is(tvErr, releaseparser.ErrInvalidTVTitle) {
			t.Fatalf("malformed or oversized input errors = (%v, %v)", movieErr, tvErr)
		}
	}
	_, err := engine.ParseTV("Harbor Signal")
	if !errors.Is(err, releaseparser.ErrNotParsed) {
		t.Fatalf("numberless TV parse error = %v", err)
	}
	parsed, err := engine.ParseTVRelease("Harbor Signal 1080p WEB-DL x264-QUAY")
	if err != nil || parsed.Structure.Title != "" || parsed.Attributes.Resolution != 1080 || !parsed.NamedSource {
		t.Fatalf("numberless TV facts = %+v, %v", parsed, err)
	}
}
