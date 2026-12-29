package acquisition

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
)

type syntheticHosts struct{ calls int }

func (h *syntheticHosts) Resolve(_ context.Context, link payload.Link) (payload.Resolution, error) {
	h.calls++
	return payload.Resolution{URL: payload.NewSecret(link.URL.Reveal() + "?t=synthetic-token")}, nil
}

func TestReleaseLinkGroupsResolveAtGrabTimeOnly(t *testing.T) {
	release := Release{GUID: "g1", Key: "g1", Title: "Synthetic.Release", LinkGroups: []payload.LinkGroup{{
		Size:  1 << 20,
		Links: []payload.Link{{Host: "hosta", URL: payload.NewSecret("https://hosta.example/f/synthetic-token")}},
	}}}
	data, err := json.Marshal(release)
	if err != nil || strings.Contains(string(data), "synthetic-token") || strings.Contains(string(data), "hosta") {
		t.Fatalf("release JSON must not carry link groups: %s, %v", data, err)
	}
	var decoded Release
	if err := json.Unmarshal([]byte(`{"guid":"g","key":"g","title":"t","priority":0,"LinkGroups":[{"Links":[{"Host":"x"}]}]}`), &decoded); err != nil || decoded.LinkGroups != nil {
		t.Fatalf("public input must not set link groups: %+v, %v", decoded.LinkGroups, err)
	}

	// P1 has no host resolver, so the step is inactive.
	if _, err := ResolveRelease(context.Background(), &release, nil, payload.Preferences{}); !errors.Is(err, payload.ErrDDLInactive) {
		t.Fatalf("without a resolver: %v", err)
	}
	if _, err := ResolveRelease(context.Background(), &Release{GUID: "g2"}, &syntheticHosts{}, payload.Preferences{}); !errors.Is(err, payload.ErrDDLInactive) {
		t.Fatalf("without link groups: %v", err)
	}
	hosts := &syntheticHosts{}
	plan, err := ResolveRelease(context.Background(), &release, hosts, payload.Preferences{})
	if err != nil || hosts.calls != 1 || len(plan.Groups) != 1 || plan.Groups[0].Links[0].Host != "hosta" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
}
