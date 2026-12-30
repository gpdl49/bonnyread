package client

import (
	"context"
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
)

type fakeNZBFast struct {
	observed nzbfast.Observation
	receipt  nzbfast.AddReceipt
	err      error
	category string
}

func (f *fakeNZBFast) CheckVersion(context.Context) error { return nil }
func (f *fakeNZBFast) AddForCategory(_ context.Context, category, _ string, _ []byte) (nzbfast.AddReceipt, error) {
	f.category = category
	return f.receipt, f.err
}
func (f *fakeNZBFast) Observe(context.Context, string, string) (nzbfast.Observation, error) {
	return f.observed, f.err
}

func TestNZBFastAdapter(t *testing.T) {
	f := &fakeNZBFast{receipt: nzbfast.AddReceipt{ClientID: "nzo1"}}
	a := NZBFastAdapter{Transport: f, Category: nzbfast.MovieCategory}
	ctx := context.Background()
	if ref, err := a.Add(ctx, AddRequest{Marker: "m", Payload: payload.NZB{Document: payload.NewSecret("<nzb/>")}, Category: nzbfast.TVCategory}); err != nil || ref != "nzo1" || f.category != nzbfast.TVCategory {
		t.Fatalf("Add = %q %v %q", ref, err, f.category)
	}
	if _, err := a.Add(ctx, AddRequest{Marker: "m", Payload: payload.Magnet{}}); !errors.Is(err, ErrRejected) {
		t.Fatalf("magnet to NZBFast = %v", err)
	}
	f.receipt = nzbfast.AddReceipt{ClientID: "nzo2", Held: true}
	var held ErrHeld
	if _, err := a.Add(ctx, AddRequest{Marker: "m", Payload: payload.NZB{Document: payload.NewSecret("<nzb/>")}}); !errors.As(err, &held) || held.Ref != "nzo2" || Definitive(err) {
		t.Fatalf("held = %v", err)
	}
	f.observed = nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}
	snap, err := a.List(ctx, ListScope{Marker: "m"})
	if err != nil || !snap.Complete || len(snap.Items) != 0 {
		t.Fatalf("absent = %+v %v", snap, err)
	}
	f.observed = nzbfast.Observation{Phase: "importing", Detail: "history_settled", ClientID: "nzo1", Storage: "/dl/x"}
	snap, _ = a.List(ctx, ListScope{Marker: "m"})
	got, _ := snap.Match("nzo1", "m")
	if got == nil || !got.Done || got.OutputPath != "/dl/x" || got.Settlement.Detail != "history_settled" {
		t.Fatalf("settled = %+v", got)
	}
	f.observed = nzbfast.Observation{Phase: "failed", Detail: nzbfast.DetailEncrypted, ClientID: "nzo1"}
	snap, err = a.List(ctx, ListScope{Marker: "m"})
	got, _ = snap.Match("nzo1", "m")
	if err != nil || got == nil || got.State != StateFailed || got.FailReason != FailEncrypted || got.Done {
		t.Fatalf("locked observation = %+v, %v", got, err)
	}
	if snap, _ := a.List(ctx, ListScope{Kind: ScopeAll}); snap.Complete {
		t.Fatal("an unscoped NZBFast listing must not be complete")
	}
	if (TorrentAdapter{Kind: Blackhole}).Caps().Progress {
		t.Fatal("blackhole reports no progress")
	}
}
