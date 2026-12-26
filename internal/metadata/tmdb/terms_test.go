package tmdb

import (
	"encoding/json"
	"slices"
	"testing"
)

// The document is invented, shaped like a TMDb movie with appended responses.
func TestPurgeDocumentKeepsIdentityAndDropsDescriptions(t *testing.T) {
	doc := json.RawMessage(`{
		"id": 900001, "title": "Invented Film", "original_title": "Film Inventé", "release_date": "2031-04-05",
		"overview": "An invented overview.", "tagline": "Invented.", "vote_average": 7.25, "vote_count": 12,
		"popularity": 3.5, "poster_path": "/poster.jpg", "backdrop_path": null, "imdb_id": "tt9000001",
		"external_ids": {"imdb_id": "tt9000001", "tvdb_id": 0},
		"images": {"posters": [{"file_path": "/poster.jpg"}, {"file_path": "/second.png"}], "logos": [{"file_path": "/logo.svg"}]},
		"release_dates": {"results": [{"iso_3166_1": "XA", "release_dates": [{"release_date": "2031-04-05T00:00:00.000Z", "certification": "X12", "type": 3}]}]},
		"translations": {"translations": [{"iso_639_1": "xx", "data": {"title": "Invented XX", "overview": "XX overview", "tagline": "XX"}}]},
		"belongs_to_collection": {"id": 77, "name": "Invented Collection", "poster_path": "/collection.jpg"}
	}`)
	kept, images, err := PurgeDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"belongs_to_collection":{"id":77,"name":"Invented Collection"},"external_ids":{"imdb_id":"tt9000001","tvdb_id":0},` +
		`"id":900001,"imdb_id":"tt9000001","original_title":"Film Inventé","release_date":"2031-04-05",` +
		`"release_dates":{"results":[{"iso_3166_1":"XA","release_dates":[{"release_date":"2031-04-05T00:00:00.000Z","type":3}]}]},` +
		`"title":"Invented Film","translations":{"translations":[{"data":{"title":"Invented XX"},"iso_639_1":"xx"}]}}`
	if string(kept) != want {
		t.Errorf("kept =\n%s\nwant\n%s", kept, want)
	}
	if wantImages := []string{"/collection.jpg", "/logo.svg", "/poster.jpg", "/second.png"}; !slices.Equal(images, wantImages) {
		t.Errorf("images = %v, want %v", images, wantImages)
	}
	again, more, err := PurgeDocument(kept)
	if err != nil || string(again) != want || len(more) != 0 {
		t.Errorf("purge is not idempotent: %s %v %v", again, more, err)
	}
}

func TestPurgeDocumentDropsTVContentRatings(t *testing.T) {
	kept, _, err := PurgeDocument(json.RawMessage(`{"id": 5, "name": "Invented Show", "first_air_date": "2030-01-01",
		"content_ratings": {"results": [{"iso_3166_1": "XA", "rating": "X-14"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"first_air_date":"2030-01-01","id":5,"name":"Invented Show"}`; string(kept) != want {
		t.Errorf("kept = %s", kept)
	}
	if _, _, err := PurgeDocument(json.RawMessage(`{`)); err == nil {
		t.Error("invalid JSON was accepted")
	}
}
