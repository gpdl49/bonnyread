package score

import "testing"

func TestBest(t *testing.T) {
	r := Best("Dune Part Two", []string{"Wrong", "dune part two.srt", "DUNE PART TWO"})
	if r.Index != 2 || r.Distance != 0 || r.Scored != 3 {
		t.Fatalf("got %+v", r)
	}
	if r := Best("x", nil); r.Index != -1 {
		t.Fatalf("empty: %+v", r)
	}
}
