package plugintest

import (
	"bytes"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

func TestPackageIsValid(t *testing.T) {
	s := NewSigner(t)
	data := Package(t, Manifest("example.valid", "1.0.0", nil), MinimalWASM, &s)
	pkg, err := bundle.Read("x.bnyplug", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Manifest.ID != "example.valid" || pkg.Signature == nil {
		t.Fatalf("unexpected package %+v", pkg.Manifest)
	}
}
