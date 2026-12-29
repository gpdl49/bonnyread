package lan

import (
	"github.com/libp2p/zeroconf/v2"
)

// ServiceType is the DNS-SD service type of API-089.
const ServiceType = "_bonnyread._tcp"

// Advertisement is a running mDNS responder.
type Advertisement interface{ Shutdown() }

// Advert is what the server announces. TXT keys: `id` (server ID), `fp`
// (certificate fingerprint), `path` (base path, `/` when none), `tls=1`
// and `v` (API version).
type Advert struct {
	Instance string
	Host     string // without `.local`
	Port     int
	IPs      []string
	TXT      []string
}

// AdvertiseFunc starts an advertisement; tests replace it.
type AdvertiseFunc func(Advert) (Advertisement, error)

// Advertise announces the service with a responder bound to every multicast
// interface. The host name is distinct from the OS's own `.local` name so
// it never contends with the system responder for that record.
func Advertise(a Advert) (Advertisement, error) {
	return zeroconf.RegisterProxy(a.Instance, ServiceType, "local.", a.Port, a.Host, a.IPs, a.TXT, nil)
}
