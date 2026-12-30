package app

import (
	"bytes"
	"encoding/json"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"slices"
	"strings"
	"testing"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

type tvNotificationRoute struct {
	Event  contract.Envelope
	Source contract.Source
	Data   struct {
		DownloadID     string
		ReleaseTitle   string
		Reason         string
		ReasonCode     string
		ReasonText     string
		Actions        []string
		Source         string
		SourcePath     string
		TransferMethod string
		Inode          string
		Targets        []struct{ ItemID, Slot string }
		File           *struct {
			ID, RootID, Path string
			SizeBytes        int64
		}
	} `json:"-"`
}

func wantTVNotifications(t *testing.T, app *App, nzbURL string, kinds ...string) map[string]tvNotificationRoute {
	t.Helper()
	jobs, err := app.store.Queue.JobList(t.Context(), river.NewJobListParams().Kinds("event:notify.route"))
	if err != nil {
		t.Fatal(err)
	}
	// The import outcome events (IMP-095) have their own tests; these
	// checks are about the download and file notifications.
	imports := []string{contract.ImportCompleted, contract.ImportRejected}
	saved, err := app.store.Catalog.Event.Query().Where(event.TopicEQ("notifications"), event.TypeNotIn(imports...)).Count(t.Context())
	routed := jobs.Jobs[:0:0]
	for _, job := range jobs.Jobs {
		var route tvNotificationRoute
		if json.Unmarshal(job.EncodedArgs, &route) == nil && slices.Contains(imports, route.Event.Type) {
			continue
		}
		routed = append(routed, job)
	}
	if err != nil || saved != len(kinds) || len(routed) != len(kinds) {
		t.Fatalf("notification events = %d (%v), route jobs = %d, want %v", saved, err, len(routed), kinds)
	}
	routes := make(map[string]tvNotificationRoute, len(kinds))
	for _, job := range routed {
		urlPrefix, _, _ := strings.Cut(nzbURL, "&")
		for _, secret := range []string{urlPrefix, syntheticIndexerKey, "fixture-downloader-key"} {
			if secret != "" && bytes.Contains(job.EncodedArgs, []byte(secret)) {
				t.Fatal("route job contains a fixture URL or credential")
			}
		}
		var route tvNotificationRoute
		if err := json.Unmarshal(job.EncodedArgs, &route); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(route.Event.Data, &route.Data); err != nil {
			t.Fatal(err)
		}
		subject := route.Event.Subject
		if route.Event.SpecVersion != contract.Version || route.Source.Subject != subject ||
			subject.Kind != "tv" || subject.ID == "" || subject.Slot != tv.MonitoringSlotID ||
			route.Data.DownloadID == "" || route.Data.ReleaseTitle == "" || len(route.Data.Targets) != 1 ||
			route.Data.Targets[0].ItemID != subject.ID || route.Data.Targets[0].Slot != subject.Slot {
			t.Fatalf("invalid TV notification: %+v %+v", subject, route.Data)
		}
		routes[route.Event.Type] = route
	}
	for _, kind := range kinds {
		if _, ok := routes[kind]; !ok {
			t.Errorf("missing %s notification", kind)
		}
	}
	return routes
}
