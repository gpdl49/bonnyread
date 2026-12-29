package nzbfast

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestRemoveDeletesOnlyTheMarkersItems(t *testing.T) {
	const marker = "0190a7c2-3b1a-7cc0-9d4e-0f6a5b4c3d2e"
	var deletes []string
	acknowledge := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case query.Get("name") == "delete":
			deletes = append(deletes, query.Get("mode")+":"+query.Get("value")+":"+query.Get("del_files"))
			fmt.Fprintf(w, `{"status":%t}`, acknowledge)
		case query.Get("mode") == "queue":
			fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":"q1","filename":%q,"status":"Downloading"},{"nzo_id":"q2","filename":"other","status":"Downloading"}],"noofslots":2,"noofslots_total":2}}`, marker)
		default:
			// The unmanaged row stands for a search that matched too much.
			fmt.Fprintf(w, `{"history":{"slots":[{"nzo_id":"h1","name":%q,"status":"Failed"},{"nzo_id":"h2","name":"other","status":"Failed"}],"noofslots":2}}`, marker)
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "key")
	if err != nil {
		t.Fatal(err)
	}
	found, err := client.Remove(context.Background(), marker, "h1", true)
	if err != nil || !found {
		t.Fatalf("found %t err %v", found, err)
	}
	if want := []string{"queue:q1:1", "history:h1:1"}; !slices.Equal(deletes, want) {
		t.Fatalf("deletes = %v, want %v", deletes, want)
	}
	acknowledge = false
	if _, err := client.Remove(context.Background(), marker, "", false); err == nil {
		t.Fatal("an unacknowledged delete succeeded")
	}
}
