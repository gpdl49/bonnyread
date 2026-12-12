package main

import (
	"encoding/json"
	"testing"
)

func TestControlledMovie(t *testing.T) {
	for _, parser := range subjects {
		t.Run(parser.name, func(t *testing.T) {
			for _, c := range readFixtures("control.jsonl") {
				got := parser.parse(c.Title, c.App)
				for field, want := range c.Expected {
					if !agrees(field, want, got, true) {
						t.Errorf("%s: %s = %v, want %s", c.Title, field, got[field], want)
					}
				}
			}
		})
	}
}

func TestAgreementUsesAssertionsAndDoesNotCreditMissingFields(t *testing.T) {
	got := fields{"language": []string{"english", "french"}, "episodes": []int{3, 2}}
	if !agrees("language", json.RawMessage(`["English"]`), got, false) {
		t.Error("Arr language membership assertion should allow an additional language")
	}
	if agrees("language_count", json.RawMessage(`1`), got, false) {
		t.Error("Arr language count assertion should reject an additional language")
	}
	if !agrees("episodes", json.RawMessage(`[2,3]`), got, false) {
		t.Error("equivalent episode collections should compare without regard to order")
	}
	if agrees("real", json.RawMessage(`0`), got, false) {
		t.Error("an unavailable observation should never agree")
	}
}
