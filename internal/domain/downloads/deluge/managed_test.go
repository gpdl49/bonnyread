package deluge

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const attemptID = "0190d3c0-0000-7000-8000-7000abcdef12"
const expectedDir = "/downloads/bonnyread-movies/" + attemptID

func TestManagedAdd(t *testing.T) {
	data, id := privateMetainfo("")
	probe := lookup
	probe.params = strings.ReplaceAll(probe.params, hash, id)
	add := fileStep(data, id)
	add.params = strings.Replace(add.params, `{"add_paused":true}`, `{"add_paused":true,"auto_managed":false,"move_completed":false,"remove_at_ratio":false,"shared":false,"download_location":"`+expectedDir+`"}`, 1)
	dir, err := ManagedMovieDir("/downloads", attemptID)
	if err != nil || dir != expectedDir {
		t.Fatalf("directory: %q %v", dir, err)
	}
	for _, tc := range []struct {
		name            string
		duplicate, drop bool
		want            error
	}{
		{"new", false, false, nil}, {"duplicate", true, false, ErrDuplicate}, {"lost", false, true, ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := probe, add
			steps := []step{first, second}
			if tc.duplicate {
				first.result = fmt.Sprintf(`{%q:{"name":"x","state":"Paused"}}`, id)
				steps = []step{first}
			} else {
				steps[1].dropReply = tc.drop
			}
			got, err := session(t, steps...).AddManagedFilePaused(t.Context(), data, id, "/downloads", attemptID)
			if !errors.Is(err, tc.want) || (tc.want == nil && got != id) || (tc.want != nil && got != "") {
				t.Fatalf("add: %q %v", got, err)
			}
		})
	}
}

func TestManagedRefusalBeforeLookup(t *testing.T) {
	s := session(t)
	data, id := privateMetainfo("")
	for _, tc := range []struct{ root, marker, hash string }{
		{"relative", attemptID, id}, {"/", attemptID, id}, {"/a/../downloads", attemptID, id},
		{"/downloads", "../" + attemptID, id}, {"/downloads", strings.ToUpper(attemptID), id},
		{"/downloads", attemptID, ""}, {"/downloads", attemptID, hash},
	} {
		got, err := s.AddManagedFilePaused(t.Context(), data, tc.hash, tc.root, tc.marker)
		if got != "" || !errors.Is(err, ErrConfig) {
			t.Fatalf("unexpected acceptance: %v", err)
		}
	}
}
