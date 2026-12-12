// Package fixture serves the controlled metadata, Newznab and NNTP inputs
// for the first live milestone.
package fixture

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	_ "embed"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	MovieTitle    = "Lantern Harbor"
	MovieYear     = 2024
	AcceptedGUID  = "lantern-harbor-1080p"
	AcceptedTitle = "Lantern.Harbor.2024.1080p.WEB-DL.H264-Bonnyread"
	RejectedGUID  = "lantern-harbor-720p"
	RejectedTitle = "Lantern.Harbor.2024.720p.WEB-DL.H264-Bonnyread"
	MediaName     = "Lantern Harbor (2024).mp4"
	messageID     = "lantern-harbor-1@bonnyread.invalid"
	group         = "alt.binaries.bonnyread.fixture"
)

//go:embed lantern-harbor.mp4
var media []byte

//go:embed movie.json
var movie []byte

//go:embed profile.json
var profile []byte

type release struct {
	Title     string    `xml:"title"`
	GUID      string    `xml:"guid"`
	Link      string    `xml:"link"`
	Category  string    `xml:"category"`
	Published string    `xml:"pubDate"`
	Enclosure enclosure `xml:"enclosure"`
}

type enclosure struct {
	URL    string `xml:"url,attr"`
	Length int    `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

type feed struct {
	XMLName   xml.Name `xml:"rss"`
	Version   string   `xml:"version,attr"`
	Namespace string   `xml:"xmlns:newznab,attr"`
	Channel   channel  `xml:"channel"`
}

type channel struct {
	Title string    `xml:"title"`
	Items []release `xml:"item"`
}

func HTTP(publicURL *url.URL, indexerKey string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /metadata/movie", document("application/json", movie))
	mux.HandleFunc("GET /profiles/movies", document("application/json", profile))
	mux.HandleFunc("GET /api", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if !matches(query.Get("apikey"), indexerKey) {
			http.Error(w, "invalid fixture indexer credential", http.StatusUnauthorized)
			return
		}
		switch query.Get("t") {
		case "caps":
			document("application/xml", []byte(`<?xml version="1.0"?><caps><server title="Bonnyread Fixture"/><limits default="2" max="2"/><searching><search available="yes" supportedParams="q"/><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>`))(w, r)
		case "movie", "search":
			result := feed{
				Version: "2.0", Namespace: "http://www.newznab.com/DTD/2010/feeds/attributes/",
				Channel: channel{Title: "Bonnyread Fixture"},
			}
			if strings.EqualFold(query.Get("q"), MovieTitle) && (query.Get("year") == "" || query.Get("year") == "2024") {
				result.Channel.Items = []release{
					candidate(publicURL, indexerKey, AcceptedGUID, AcceptedTitle),
					candidate(publicURL, indexerKey, RejectedGUID, RejectedTitle),
				}
			}
			w.Header().Set("Content-Type", "application/rss+xml")
			_ = xml.NewEncoder(w).Encode(result)
		default:
			http.Error(w, "unsupported fixture query", http.StatusBadRequest)
		}
	})
	mux.HandleFunc("GET /get/{guid}", func(w http.ResponseWriter, r *http.Request) {
		if !matches(r.URL.Query().Get("apikey"), indexerKey) {
			http.Error(w, "invalid fixture indexer credential", http.StatusUnauthorized)
			return
		}
		if r.PathValue("guid") != AcceptedGUID {
			http.NotFound(w, r)
			return
		}
		document("application/x-nzb", nzb())(w, r)
	})
	return mux
}

func document(contentType string, content []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(content)
	}
}

func candidate(base *url.URL, key, guid, title string) release {
	link := base.JoinPath("get", guid)
	link.RawQuery = url.Values{"apikey": {key}}.Encode()
	return release{
		Title: title, GUID: guid, Link: link.String(), Category: "Movies",
		Published: "Thu, 12 Dec 2024 12:00:00 GMT",
		Enclosure: enclosure{URL: link.String(), Length: len(media), Type: "application/x-nzb"},
	}
}

func nzb() []byte {
	return fmt.Appendf(nil, `<?xml version="1.0" encoding="UTF-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
  <file poster="Bonnyread Fixture &lt;fixture@bonnyread.invalid&gt;" date="1734004800" subject="Bonnyread Fixture - &quot;%s&quot; yEnc (1/1)">
    <groups><group>%s</group></groups>
    <segments><segment bytes="%d" number="1">%s</segment></segments>
  </file>
</nzb>
`, MediaName, group, len(articleBody()), messageID)
}

func matches(value, expected string) bool {
	return expected != "" && subtle.ConstantTimeCompare([]byte(value), []byte(expected)) == 1
}

// ServeNNTP serves one immutable yEnc article to an authenticated NNTP client.
func ServeNNTP(listener net.Listener, username, password string) error {
	body := articleBody()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go serveArticle(conn, username, password, body)
	}
}

func serveArticle(conn net.Conn, username, password string, article []byte) {
	defer conn.Close()
	in := bufio.NewReaderSize(conn, 4096)
	out := bufio.NewWriter(conn)
	if _, err := fmt.Fprint(out, "201 Bonnyread fixture ready\r\n"); err != nil {
		return
	}
	var pendingUser, authenticated bool
	for {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		if err := out.Flush(); err != nil {
			return
		}
		line, err := in.ReadSlice('\n')
		if err != nil {
			return
		}
		command, rest, _ := strings.Cut(strings.TrimSpace(string(line)), " ")
		switch strings.ToUpper(command) {
		case "CAPABILITIES":
			fmt.Fprint(out, "101 Capability list\r\nVERSION 2\r\nREADER\r\nAUTHINFO USER\r\n.\r\n")
		case "AUTHINFO":
			mode, value, _ := strings.Cut(rest, " ")
			switch strings.ToUpper(mode) {
			case "USER":
				pendingUser = matches(value, username)
				fmt.Fprint(out, "381 Password required\r\n")
			case "PASS":
				authenticated = pendingUser && matches(value, password)
				pendingUser = false
				if authenticated {
					fmt.Fprint(out, "281 Authentication accepted\r\n")
				} else {
					fmt.Fprint(out, "481 Authentication rejected\r\n")
				}
			default:
				fmt.Fprint(out, "501 Syntax error\r\n")
			}
		case "MODE":
			fmt.Fprint(out, "201 Reader mode\r\n")
		case "QUIT":
			fmt.Fprint(out, "205 Closing connection\r\n")
			_ = out.Flush()
			return
		case "GROUP":
			switch {
			case !authenticated:
				fmt.Fprint(out, "480 Authentication required\r\n")
			case rest != group:
				fmt.Fprint(out, "411 No such group\r\n")
			default:
				fmt.Fprintf(out, "211 1 1 1 %s\r\n", group)
			}
		case "BODY", "ARTICLE", "STAT":
			switch {
			case !authenticated:
				fmt.Fprint(out, "480 Authentication required\r\n")
			case rest != "<"+messageID+">" && rest != "1":
				fmt.Fprint(out, "430 No such article\r\n")
			default:
				switch strings.ToUpper(command) {
				case "BODY":
					fmt.Fprintf(out, "222 0 <%s>\r\n", messageID)
				case "ARTICLE":
					fmt.Fprintf(out, "220 0 <%s>\r\nSubject: %s\r\nMessage-ID: <%s>\r\nNewsgroups: %s\r\n\r\n", messageID, MediaName, messageID, group)
				case "STAT":
					fmt.Fprintf(out, "223 0 <%s>\r\n", messageID)
					continue
				}
				out.Write(article)
				fmt.Fprint(out, ".\r\n")
			}
		default:
			fmt.Fprint(out, "500 Command not supported\r\n")
		}
	}
}

func articleBody() []byte {
	var article bytes.Buffer
	fmt.Fprintf(&article, "=ybegin line=128 size=%d name=%s\r\n", len(media), MediaName)
	width := 0
	for _, value := range media {
		encoded := value + 42
		escape := encoded == 0 || encoded == '\n' || encoded == '\r' || encoded == '=' || encoded == '\t' || encoded == ' ' || encoded == '.'
		if escape {
			article.WriteByte('=')
			encoded += 64
			width++
		}
		article.WriteByte(encoded)
		width++
		if width >= 127 {
			article.WriteString("\r\n")
			width = 0
		}
	}
	if width > 0 {
		article.WriteString("\r\n")
	}
	fmt.Fprintf(&article, "=yend size=%d crc32=%08x\r\n", len(media), crc32.ChecksumIEEE(media))
	return article.Bytes()
}
