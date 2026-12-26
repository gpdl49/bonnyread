package pcdcodec

import "testing"

func TestPresetEnumsRoundTrip(t *testing.T) {
	for _, value := range radarrColon {
		mode, ok := RadarrColon(value)
		if back, ok2 := RadarrColonValue(mode); !ok || !ok2 || back != value {
			t.Fatalf("radarr colon %q → %q → %q", value, mode, back)
		}
	}
	for i := range colonModes {
		mode, ok := SonarrColon(int64(i))
		if back, ok2 := SonarrColonValue(mode); !ok || !ok2 || back != int64(i) {
			t.Fatalf("sonarr colon %d → %q → %d", i, mode, back)
		}
	}
	for i := range multiStyles {
		style, ok := MultiStyle(int64(i))
		if back, ok2 := MultiStyleValue(style); !ok || !ok2 || back != int64(i) {
			t.Fatalf("multi style %d → %q → %d", i, style, back)
		}
	}
	for value := range propers {
		policy, ok := Propers(value)
		if back, ok2 := PropersValue(policy); !ok || !ok2 || back != value {
			t.Fatalf("propers %q → %q → %q", value, policy, back)
		}
	}
	if _, ok := RadarrColon("x"); ok {
		t.Fatal("unknown radarr colon decoded")
	}
	if _, ok := RadarrColonValue("custom"); ok {
		t.Fatal("radarr has no custom colon mode")
	}
	if _, ok := SonarrColon(6); ok {
		t.Fatal("unknown sonarr colon decoded")
	}
	if kind, name, ok := SplitPresetName(PresetName(KindTV, "a/b")); !ok || kind != KindTV || name != "a/b" {
		t.Fatalf("split = %q %q %v", kind, name, ok)
	}
	for _, bad := range []string{"Default", "music/x", "movie/"} {
		if _, _, ok := SplitPresetName(bad); ok {
			t.Fatalf("%q split", bad)
		}
	}
}
