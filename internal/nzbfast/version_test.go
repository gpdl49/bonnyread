package nzbfast

import "testing"

func TestQualifiedReleaseRange(t *testing.T) {
	qualified := []string{"1.12.0", "1.10.0", "1.9.0"}
	for _, test := range []struct {
		release string
		warn    bool
		refuse  bool
	}{
		{release: "1.9.0"},
		{release: "1.10.0"},
		{release: "1.12.0"},
		{release: "1.13.0", warn: true},
		{release: "2.0.0", warn: true},
		{release: "1.8.9", refuse: true},
		{release: "1.11.0", refuse: true},
	} {
		t.Run(test.release, func(t *testing.T) {
			warning, err := checkQualifiedVersion(test.release, qualified)
			if (warning != "") != test.warn || (err != nil) != test.refuse {
				t.Errorf("unexpected compatibility result: warning %q, error %v", warning, err)
			}
		})
	}
}
