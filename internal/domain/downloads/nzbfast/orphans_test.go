package nzbfast

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestOrphanReceiptBelongsToTheSubmittedClientAndCategory(t *testing.T) {
	const ref = "SABnzbd_nzo_nzbfast9"
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"status":true,"nzo_ids":[%q],"held":[]}`, ref)
	})
	first := httptest.NewServer(handler)
	defer first.Close()
	second := httptest.NewServer(handler)
	defer second.Close()
	dir := t.TempDir()
	open := func(origin string) *Client {
		client, err := New(origin, "test-key")
		if err != nil {
			t.Fatal(err)
		}
		client.EnableOrphanReceipts(dir)
		return client
	}
	client := open(first.URL)
	marker := uuid.NewString()
	if _, err := client.AddForCategory(t.Context(), TVCategory, marker, []byte("<nzb/>")); err != nil {
		t.Fatal(err)
	}
	if !open(first.URL).OwnsOrphan(TVCategory, marker, ref) {
		t.Fatal("acknowledged receipt did not survive client reconstruction")
	}
	if open(second.URL).OwnsOrphan(TVCategory, marker, ref) || client.OwnsOrphan(MovieCategory, marker, ref) {
		t.Fatal("receipt authorized a different client target or category")
	}
}
