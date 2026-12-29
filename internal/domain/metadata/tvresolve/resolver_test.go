package tvresolve

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
)

type fetchFunc func(context.Context, metadata.Ref, metadata.FetchOpts) (metadata.Doc, error)

func (f fetchFunc) Fetch(ctx context.Context, ref metadata.Ref, opts metadata.FetchOpts) (metadata.Doc, error) {
	return f(ctx, ref, opts)
}

type searchFunc func(context.Context, metadata.Query) ([]metadata.Candidate, error)

func (s searchFunc) Search(ctx context.Context, query metadata.Query) ([]metadata.Candidate, error) {
	return s(ctx, query)
}

func TestResolve(t *testing.T) {
	series := metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: "51"}
	first := metadata.Candidate{Ref: metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: "42"}, Name: "Quiet Harbor"}
	second := metadata.Candidate{Ref: metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: "43"}, Name: "Quiet Harbor Again"}
	episode := metadata.Candidate{Ref: metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Episode, ID: "123"}}
	unavailable := errors.New("TVDB unavailable")
	for _, tc := range []struct {
		name       string
		ids        tmdb.ExternalIDs
		matches    []metadata.Candidate
		searchErr  error
		searched   bool
		selection  bool
		candidates []metadata.Candidate
		want       metadata.Ref
		wantIMDb   string
	}{
		{name: "direct TVDB ID wins", ids: tmdb.ExternalIDs{TVDBID: 42, IMDbID: "tt0000051"}, want: first.Ref, wantIMDb: "tt0000051"},
		{name: "unique IMDb series ignores episodes and duplicate hits", ids: tmdb.ExternalIDs{IMDbID: "tt0000051"}, matches: []metadata.Candidate{episode, first, first}, searched: true, want: first.Ref, wantIMDb: "tt0000051"},
		{name: "ambiguous IMDb series requires selection", ids: tmdb.ExternalIDs{IMDbID: "tt0000051"}, matches: []metadata.Candidate{episode, first, second}, searched: true, selection: true, candidates: []metadata.Candidate{first, second}},
		{name: "invalid IMDb link still resolves by TVDB ID", ids: tmdb.ExternalIDs{TVDBID: 42, IMDbID: "ttjunk"}, want: first.Ref},
		{name: "missing IMDb series requires selection", ids: tmdb.ExternalIDs{IMDbID: "tt0000051"}, searched: true, searchErr: metadata.ErrNotFound, selection: true},
		{name: "no usable remote ID requires selection", ids: tmdb.ExternalIDs{IMDbID: "tt0000000"}, selection: true},
		{name: "provider outage is propagated", ids: tmdb.ExternalIDs{IMDbID: "tt0000051"}, searched: true, searchErr: unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fetchFunc(func(_ context.Context, ref metadata.Ref, opts metadata.FetchOpts) (metadata.Doc, error) {
				if ref != series || opts != (metadata.FetchOpts{}) {
					t.Fatalf("unexpected TMDb fetch %v with %+v", ref, opts)
				}
				return metadata.FetchResult{Record: &tmdb.TV{ID: 51, ExternalIDs: tc.ids}}, nil
			})
			searched := false
			target := searchFunc(func(_ context.Context, query metadata.Query) ([]metadata.Candidate, error) {
				searched = true
				if query != (metadata.Query{RemoteID: "tt0000051"}) {
					t.Fatalf("unexpected TVDB search %+v", query)
				}
				return tc.matches, tc.searchErr
			})
			got, err := Resolve(t.Context(), source, target, series)
			if got.Ref != tc.want || searched != tc.searched {
				t.Fatalf("Resolve() = %v, searched %t, want %v, searched %t", got, searched, tc.want, tc.searched)
			}
			if got.IMDbID != tc.wantIMDb {
				t.Fatalf("IMDb link = %q, want %q", got.IMDbID, tc.wantIMDb)
			}
			if tc.selection {
				var selection *SelectionRequired
				if !errors.As(err, &selection) || !slices.Equal(selection.Candidates, tc.candidates) {
					t.Fatalf("Resolve() error = %#v, want manual selection with %v", err, tc.candidates)
				}
				return
			}
			if !errors.Is(err, tc.searchErr) {
				t.Fatalf("Resolve() error = %v, want %v", err, tc.searchErr)
			}
		})
	}
}

func TestResolveValidatesTMDbSeries(t *testing.T) {
	valid := metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: "51"}
	wrongID := fetchFunc(func(context.Context, metadata.Ref, metadata.FetchOpts) (metadata.Doc, error) {
		return metadata.FetchResult{Record: &tmdb.TV{ID: 52, ExternalIDs: tmdb.ExternalIDs{TVDBID: 42}}}, nil
	})
	if ref, err := Resolve(t.Context(), wrongID, nil, valid); err == nil || ref != (Resolution{}) {
		t.Fatalf("Resolve() accepted a mismatched TMDb response: %v, %v", ref, err)
	}
	valid.Kind = metadata.Movie
	if ref, err := Resolve(t.Context(), nil, nil, valid); err == nil || ref != (Resolution{}) {
		t.Fatalf("Resolve() accepted a movie reference: %v, %v", ref, err)
	}
}
