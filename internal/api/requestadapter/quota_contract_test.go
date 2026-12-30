package requestadapter

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func TestRequestQuotaContract(t *testing.T) {
	doc, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	for path, perm := range map[string]string{"/api/v1/users/me/quota": "authenticated", "/api/v1/users/{id}/quota": "user:read"} {
		op := doc.Paths.Value(path).Get
		if op.Extensions["x-permission"] != perm {
			t.Fatalf("unexpected route or permission %s", path)
		}
	}
	got := gen.RequestQuotas{"tv": {Days: 7, Limit: nullable.NewNullNullable[int64](), Remaining: nullable.NewNullNullable[int64](), ResetsAt: nullable.NewNullNullable[time.Time]()}}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if err := doc.Components.Schemas["RequestQuotas"].Value.VisitJSON(value); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
}
