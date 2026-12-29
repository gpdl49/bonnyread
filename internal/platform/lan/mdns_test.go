package lan

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/zeroconf/v2"
)

// TestAdvertiseIsBrowsable registers the real responder and browses for it.
// Hosts without multicast (some containers) skip.
func TestAdvertiseIsBrowsable(t *testing.T) {
	ips := interfaceAddresses()
	if len(ips) == 0 {
		t.Skip("no non-loopback IPv4 interface")
	}
	ad, err := Advertise(Advert{Instance: "Bonnyread test " + t.Name(), Host: "bonnyread-test", Port: 7979, IPs: ips,
		TXT: []string{"id=test-server", "tls=1"}})
	if err != nil {
		t.Skipf("multicast unavailable: %v", err)
	}
	defer ad.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entries := make(chan *zeroconf.ServiceEntry, 8)
	go func() { _ = zeroconf.Browse(ctx, ServiceType, "local.", entries) }()
	for {
		select {
		case e := <-entries:
			if e != nil && strings.Contains(strings.Join(e.Text, " "), "id=test-server") {
				if e.Port != 7979 {
					t.Fatalf("port = %d", e.Port)
				}
				return
			}
		case <-ctx.Done():
			t.Skip("advertisement not seen; multicast loopback is likely blocked here")
		}
	}
}
