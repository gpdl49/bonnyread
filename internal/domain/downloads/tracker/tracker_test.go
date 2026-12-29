package tracker

import "testing"

// Recorded announce messages per client (DLD-005). qBittorrent and
// Transmission pass the tracker's failure reason through; Deluge prefixes
// "Error: "; rTorrent wraps it in d.message.
func TestClassifyRecordedMessages(t *testing.T) {
	cases := []struct {
		client, message string
		want            Status
	}{
		{"qbittorrent", "Unregistered torrent", Unregistered},
		{"qbittorrent", "torrent not registered with this tracker", Unregistered},
		{"qbittorrent", "Torrent not found", Unregistered},
		{"qbittorrent", "Trumped", Unregistered},
		{"qbittorrent", "Torrent has been deleted.", Unregistered},
		{"qbittorrent", "Timed out", Down},
		{"qbittorrent", "", Unknown},
		{"transmission", "Unregistered torrent", Unregistered},
		{"transmission", "Could not connect to tracker", Down},
		{"transmission", "Tracker gave HTTP response code 503 (Service Unavailable)", Down},
		{"transmission", "unknown info_hash", Unregistered},
		{"deluge", "Error: Unregistered torrent", Unregistered},
		{"deluge", "Error: timed out", Down},
		{"deluge", "Error: infohash not found.", Unregistered},
		{"rtorrent", `Tracker: [Failure reason "Unregistered torrent"]`, Unregistered},
		{"rtorrent", "Tracker: [Couldn't connect to server]", Down},
		{"rtorrent", "Tracker: [Torrent not found, tracker under maintenance, try again later]", Down},
		{"any", "invalid passkey", Down},
	}
	for _, c := range cases {
		if got := Classify(c.message); got != c.want {
			t.Errorf("%s %q = %s, want %s", c.client, c.message, got, c.want)
		}
	}
}

func TestSummarise(t *testing.T) {
	cases := []struct {
		name string
		in   []Announce
		want Status
	}{
		{"none", nil, Unknown},
		{"not contacted", []Announce{{}}, Unknown},
		{"working wins", []Announce{{Contacted: true, Message: "Unregistered torrent"}, {Contacted: true, Working: true}}, OK},
		{"unregistered over down", []Announce{{Contacted: true, Message: "timed out"}, {Contacted: true, Message: "Unregistered torrent"}}, Unregistered},
		{"down", []Announce{{Contacted: true, Message: "timed out"}}, Down},
		{"failed without text", []Announce{{Contacted: true}}, Down},
	}
	for _, c := range cases {
		if got := Summarise(c.in); got != c.want {
			t.Errorf("%s = %s, want %s", c.name, got, c.want)
		}
	}
}
