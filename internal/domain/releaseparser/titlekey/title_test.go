package titlekey

import "testing"

func TestTitleKeysAndQueryText(t *testing.T) {
	for _, tc := range []struct{ title, key, query string }{
		{"Spider-Man: No Way Home", "spidermannowayhome", "Spider Man No Way Home"},
		{"Ocean’s Eleven", "oceanseleven", "Oceans Eleven"},
		{"Fast & Furious", "fastfurious", "Fast and Furious"},
		{"Monsters, Inc.", "monstersinc", "Monsters Inc"},
		{"Amélie", "amelie", "Amelie"},
		{"S.W.A.T.", "swat", "SWAT"},
		{"The Lord of the Rings", "thelordrings", "Lord of the Rings"},
		{"1899", "1899", "1899"},
		{"...And Justice for All", "andjusticeforall", "And Justice for All"},
		{"3%", "3percent", "3"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			if got := Key(tc.title); got != tc.key {
				t.Errorf("comparison key = %q, want %q", got, tc.key)
			}
			if got := SearchText(tc.title); got != tc.query {
				t.Errorf("search text = %q, want %q", got, tc.query)
			}
		})
	}
}
