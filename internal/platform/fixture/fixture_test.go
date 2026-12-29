package fixture

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"testing"
)

func TestNewznabFixture(t *testing.T) {
	origin, err := url.Parse("http://fixture.test")
	if err != nil {
		t.Fatal(err)
	}
	handler := HTTP(origin, "fixture-key")
	request := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}

	if response := request("/api?t=movie&q=Lantern+Harbor"); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search status = %d", response.Code)
	}
	response := request("/api?t=movie&q=Lantern+Harbor&year=2024&apikey=fixture-key")
	var results feed
	if err := xml.Unmarshal(response.Body.Bytes(), &results); err != nil {
		t.Fatal(err)
	}
	if len(results.Channel.Items) != 2 || results.Channel.Items[0].GUID != AcceptedGUID || results.Channel.Items[1].GUID != RejectedGUID {
		t.Fatalf("unexpected releases: %+v", results.Channel.Items)
	}
	payload := request("/get/" + AcceptedGUID + "?apikey=fixture-key")
	if payload.Code != http.StatusOK || !strings.Contains(payload.Body.String(), messageID) {
		t.Fatalf("NZB status = %d and body = %s", payload.Code, payload.Body)
	}
}

func TestNNTPFixtureDeliversSyntheticMovie(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	go serveArticle(server, "fixture-user", "fixture-password", articleBody())
	nntp := textproto.NewConn(client)
	mustRead := func(code int) {
		t.Helper()
		if _, _, err := nntp.ReadCodeLine(code); err != nil {
			t.Fatal(err)
		}
	}
	command := func(code int, line string) {
		t.Helper()
		if err := nntp.PrintfLine("%s", line); err != nil {
			t.Fatal(err)
		}
		mustRead(code)
	}

	mustRead(201)
	command(480, "BODY <"+messageID+">")
	command(381, "AUTHINFO USER fixture-user")
	command(481, "AUTHINFO PASS wrong-password")
	command(381, "AUTHINFO USER fixture-user")
	command(281, "AUTHINFO PASS fixture-password")
	command(430, "BODY <missing@bonnyread.invalid>")
	command(222, "BODY <"+messageID+">")
	body, err := io.ReadAll(nntp.DotReader())
	if err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(bytes.NewReader(body))
	if !scanner.Scan() || scanner.Text() != fmt.Sprintf("=ybegin line=128 size=%d name=%s", len(media), MediaName) {
		t.Fatalf("invalid yEnc header: %q", scanner.Text())
	}
	var decoded []byte
	var footer string
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.HasPrefix(line, []byte("=yend ")) {
			footer = scanner.Text()
			break
		}
		if len(line) > 128 {
			t.Fatalf("long yEnc line: %d bytes", len(line))
		}
		for i := 0; i < len(line); i++ {
			value := line[i]
			if value == '=' {
				i++
				if i == len(line) {
					t.Fatal("truncated yEnc escape")
				}
				value = line[i] - 64
			}
			decoded = append(decoded, value-42)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, media) {
		t.Fatal("decoded article differs from embedded movie")
	}
	if footer != fmt.Sprintf("=yend size=%d crc32=%08x", len(media), crc32.ChecksumIEEE(media)) {
		t.Fatalf("invalid yEnc footer: %q", footer)
	}
	command(205, "QUIT")
}
