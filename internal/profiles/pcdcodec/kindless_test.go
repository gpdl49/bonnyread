package pcdcodec

import "testing"

func TestKindlessQuality(t *testing.T) {
	if Quality("HDTV-480p") || !KnownQuality("HDTV-480p") || !Kindless("HDTV-480p") {
		t.Fatal("HDTV-480p is a PCD quality no kind has")
	}
	if !KnownQuality("Bluray-1080p") || Kindless("Bluray-1080p") || KnownQuality("Laserdisc") {
		t.Fatal("canonical and unknown qualities")
	}
}
