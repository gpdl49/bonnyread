package settingspreview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// hostileSecrets are the synthetic credentials planted in radarr-hostile.json
// plus the connection key. None may appear in any output.
var hostileSecrets = []string{
	testKey, "IDXSECRET-91b2c3d4", "TORSECRET-55aa66bb", "TOKSECRET-12ab34cd",
	"DLSECRET-0a1b2c3d", "DLUSER-leaky", "DLPASS-9z8y7x6w", "QBPASS-77665544",
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevSlog := slog.Default()
	prevFlags, prevOut := log.Flags(), log.Writer()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	log.SetOutput(&buf)
	t.Cleanup(func() {
		slog.SetDefault(prevSlog)
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

func assertClean(t *testing.T, label, text string) {
	t.Helper()
	for _, s := range hostileSecrets {
		if strings.Contains(strings.ToLower(text), strings.ToLower(s)) {
			t.Errorf("%s leaks secret %q", label, s)
		}
	}
	if strings.Contains(text, "LEAK") {
		i := strings.Index(text, "LEAK")
		t.Errorf("%s replays arbitrary upstream data near %q", label, text[max(0, i-40):min(len(text), i+40)])
	}
}

func TestHostilePayloadDoesNotLeak(t *testing.T) {
	logs := captureLogs(t)
	_, client := serve(t, loadFixture(t, "radarr-hostile.json"))
	p, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	assertClean(t, "preview", string(data))
	assertClean(t, "logs", logs.String())
	if logs.Len() != 0 {
		t.Errorf("preview must not log: %s", logs)
	}

	// Values carrying a known secret are withheld and flagged.
	expect(t, p, epRootFolder, "[2].path", gen.Manual, TargetMovieRoot, "<nil>")
	expect(t, p, epNaming, "movieFolderFormat", gen.Manual, TargetMovieFolder, "<nil>")
	// Values failing their type sanitizer are withheld without guessing.
	expect(t, p, epRootFolder, "[1].path", gen.Manual, TargetMovieRoot, "<nil>")
	expect(t, p, epRootFolder, "[3].path", gen.Manual, TargetMovieRoot, "<nil>")
	expect(t, p, epNaming, "standardMovieFormat", gen.Manual, TargetMovieFile, "<nil>")
	expect(t, p, epMedia, "extraFileExtensions", gen.Manual, TargetExtraExtensions, "<nil>")
	expect(t, p, epQuality, "[1].name", gen.Manual, TargetQualityProfile, "<nil>")
	expect(t, p, epQuality, "[1].items", gen.Manual, TargetQualityProfile, "Bluray-1080p")
	expect(t, p, epQuality, "[1].cutoff", gen.Manual, TargetQualityProfile, "<nil>")
	// Tag-scoped delay profiles have no equivalent.
	expect(t, p, epDelay, "[1].preferredProtocol", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epDelay, "[1].tags", gen.Unsupported, "<nil>", "<nil>")
	// The only enabled Newznab maps, but a URL with credentials or a path is
	// reduced to nothing or to its origin and needs review.
	expect(t, p, epIndexer, "[1].implementation", gen.Mapped, TargetIndexer, "Newznab")
	expect(t, p, epIndexer, "[1].fields.baseUrl", gen.Manual, TargetIndexerOrigin, "<nil>")
	expect(t, p, epIndexer, "[1].fields.apiKey", gen.Manual, TargetIndexerKey, "<nil>")
	expect(t, p, epIndexer, "[2].implementation", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epIndexer, "[3].implementation", gen.Manual, TargetIndexer, "Newznab")
	expect(t, p, epIndexer, "[3].fields.baseUrl", gen.Manual, TargetIndexerOrigin, "https://second.example.invalid")
	expect(t, p, epDownload, "[1].fields.host", gen.Manual, TargetDownloaderAddr, "<nil>")
	expect(t, p, epDownload, "[1].fields.port", gen.Manual, TargetDownloaderAddr, "8080")
	expect(t, p, epDownload, "[1].fields.useSsl", gen.Manual, TargetDownloaderAddr, "true")
	expect(t, p, epDownload, "[1].fields.urlBase", gen.Manual, TargetDownloaderAddr, "<nil>")
	expect(t, p, epDownload, "[2].implementation", gen.Unsupported, "<nil>", "<nil>")
	var creds []string
	for _, f := range p.Fields {
		if f.RequiresCredential != nil && *f.RequiresCredential {
			creds = append(creds, f.Endpoint+" "+f.Field)
		}
	}
	want := []string{
		epIndexer + " [1].fields.apiKey",
		epDownload + " [1].fields.apiKey", epDownload + " [1].fields.username", epDownload + " [1].fields.password",
	}
	if !slices.Equal(creds, want) {
		t.Errorf("credential references = %v\nwant %v", creds, want)
	}
	withheld := 0
	for _, i := range p.Issues {
		if i.Code == IssueCredentialWithheld {
			withheld++
		}
	}
	if withheld != 2 {
		t.Errorf("issues = %v, want credential_withheld for rootfolder and naming", p.Issues)
	}
}

func TestErrorsDoNotLeak(t *testing.T) {
	logs := captureLogs(t)
	for _, status := range []int{401, 403, 404, 500, 502} {
		replies := loadFixture(t, "radarr-hostile.json")
		replies[epStatus] = reply{status: status, body: `{"message":"bad key ` + testKey + ` IDXSECRET-91b2c3d4"}`}
		_, client := serve(t, replies)
		_, err := client.Preview(context.Background(), gen.Radarr)
		if err == nil {
			t.Fatalf("status %d accepted", status)
		}
		assertClean(t, "error", err.Error())
		if !errors.Is(err, ErrAuth) && !errors.Is(err, ErrUnavailable) {
			t.Errorf("status %d = %v", status, err)
		}
	}
	assertClean(t, "logs", logs.String())
}

func TestFixturesContainNoRealSecrets(t *testing.T) {
	for _, name := range []string{"radarr.json", "sonarr.json"} {
		data, err := os.ReadFile("../../testdata/settings-preview/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var paths map[string]json.RawMessage
		if err := json.Unmarshal(data, &paths); err != nil {
			t.Fatal(err)
		}
		for path := range paths {
			if !slices.Contains(endpoints, path) {
				t.Errorf("%s models non-allowlisted endpoint %s", name, path)
			}
		}
		if strings.Contains(string(data), "apikey=") || !strings.Contains(string(data), `"REDACTED"`) {
			t.Errorf("%s must keep credential values redacted", name)
		}
	}
}
