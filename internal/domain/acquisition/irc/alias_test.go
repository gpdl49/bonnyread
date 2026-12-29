package irc

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestTrackerAliasFile checks the shipped TrackerAlias map against the
// pinned upstream id lists (OPN-003, ACQ-058). Refresh the lists with
// cmd/aliasids when a feed pin moves.
func TestTrackerAliasFile(t *testing.T) {
	list := Aliases()
	if len(list) == 0 {
		t.Fatal("empty alias map")
	}
	data, err := os.ReadFile("testdata/upstream-ids.json")
	if err != nil {
		t.Fatal(err)
	}
	var upstream map[string]struct {
		Commit string   `json:"commit"`
		IDs    []string `json:"ids"`
	}
	if err := json.Unmarshal(data, &upstream); err != nil {
		t.Fatal(err)
	}
	if upstream["autobrr"].Commit != BaselineCommit {
		t.Fatalf("upstream-ids.json autobrr commit %s, baseline %s", upstream["autobrr"].Commit, BaselineCommit)
	}
	for _, a := range list {
		if a.IRC != "" && !slices.Contains(upstream["autobrr"].IDs, a.IRC) {
			t.Errorf("irc id %q is not an autobrr definition", a.IRC)
		}
		if a.Cardigann != "" && !slices.Contains(upstream["prowlarr"].IDs, a.Cardigann) {
			t.Errorf("cardigann id %q is not a Prowlarr definition", a.Cardigann)
		}
	}
	// Every baseline definition has an alias, so its RSS twin dedupes.
	for _, f := range Baseline() {
		if _, ok := AliasForIRC(Validate(f.Name, f.Data).DefID); !ok {
			t.Errorf("baseline %s has no tracker alias", f.Name)
		}
	}
}

func TestTrackerAliasExtractors(t *testing.T) {
	for _, tc := range []struct{ irc, value, want string }{
		{"torrentleech", "https://www.torrentleech.org/torrent/240001", "240001"},
		{"btn", "https://broadcasthe.net/torrents.php?id=7&torrentid=99", "99"},
		{"ptp", "https://passthepopcorn.me/torrents.php?id=1&torrentid=42", "42"},
		{"aither", "https://aither.cc/torrents/314", "314"},
		{"beyondhd", "https://beyond-hd.me/torrents/autodl?id=271", "271"},
	} {
		a, ok := AliasForIRC(tc.irc)
		if !ok {
			t.Fatalf("no alias for %s", tc.irc)
		}
		if got, ok := a.TorrentID(tc.value); !ok || got != tc.want {
			t.Errorf("%s: TorrentID(%q) = %q, %v", tc.irc, tc.value, got, ok)
		}
	}
	if a, ok := AliasForCardigann("torrentleech"); !ok || a.IRC != "torrentleech" {
		t.Fatal("cardigann lookup")
	}
	for name, file := range map[string]string{
		"one id":     "aliases:\n  - irc: a\n",
		"duplicate":  "aliases:\n  - irc: a\n    native: b\n  - irc: a\n    native: c\n",
		"no group":   "aliases:\n  - irc: a\n    native: b\n    torrent_id_extractors: ['(\\d+)']\n",
		"bad regexp": "aliases:\n  - irc: a\n    native: b\n    torrent_id_extractors: ['(?P<id>']\n",
	} {
		if _, err := ParseAliases([]byte(file)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
