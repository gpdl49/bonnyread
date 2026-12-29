package metrics

import (
	"bytes"
	"strings"
	"testing"
)

func TestEvaluationRejectionsExposition(t *testing.T) {
	p := NewProcess()
	p.ObserveUnmatchedRelease("SearchMismatch")
	p.ObserveUnmatchedRelease("synthetic unrecognized label")
	families, err := p.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	if err := WriteText(&body, families, nil); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"SearchMismatch", "UnknownTitle"} {
		if !strings.Contains(body.String(), `bonnyread_evaluation_rejections_total{code="`+code+`"} 1`) {
			t.Errorf("counter for %s is absent", code)
		}
	}
	if strings.Contains(body.String(), "synthetic unrecognized label") {
		t.Fatal("an unbounded label reached the exposition")
	}
}
