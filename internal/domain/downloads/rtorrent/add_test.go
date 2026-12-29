package rtorrent

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
)

const testAttempt = "12345678-1234-4567-8234-123456789012"
const testRoot = "/downloads/Bonnyread"
const testInfo = "d6:lengthi1e4:name1:x12:piece lengthi1e6:pieces20:01234567890123456789e"
const absentFault = "<methodResponse><fault><value><struct><member><name>faultCode</name><value><i4>-501</i4></value></member><member><name>faultString</name><value><string>Could not find info-hash.</string></value></member></struct></value></fault></methodResponse>"

func TestPausedLoad(t *testing.T) {
	data := []byte("d7:comment1:\xff4:info" + testInfo + "e")
	hash := fmt.Sprintf("%X", sha1.Sum([]byte(testInfo)))
	for _, tc := range []struct {
		name  string
		err   error
		loads int32
		reads int32
	}{
		{"confirmed", nil, 1, 8},
		{"delayed", nil, 1, 9},
		{"existing", ErrExists, 0, 0},
		{"other fault", ErrRejected, 0, 0},
		{"extra fault doc", ErrRejected, 0, 0},
		{"refused", ErrUnconfirmed, 1, 0},
		{"lost reply", ErrUnconfirmed, 1, 0},
		{"malformed reply", ErrUnconfirmed, 1, 0},
		{"service unavailable", ErrUnconfirmed, 1, 0},
		{"redirect", ErrUnconfirmed, 1, 0},
		{"still missing", ErrUnconfirmed, 1, 5},
		{"foreign", ErrUnconfirmed, 1, 1},
		{"wrong path", ErrUnconfirmed, 1, 3},
		{"wrong hash", ErrUnconfirmed, 1, 2},
		{"empty marker", ErrUnconfirmed, 1, 1},
		{"started", ErrUnconfirmed, 1, 8},
		{"active", ErrUnconfirmed, 1, 8},
		{"failed setup", ErrUnconfirmed, 1, 6},
		{"diagnostic", ErrUnconfirmed, 1, 7},
		{"replaced", ErrUnconfirmed, 1, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var loads, idx atomic.Int32
			var marker atomic.Value
			checks := []string{"d.custom1", "d.hash", "d.directory_base", "d.state", "d.is_active", "d.hashing_failed", "d.message", "d.custom1"}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/RPC2" {
					t.Error("unexpected HTTP call")
				}
				var call struct {
					Name string `xml:"methodName"`
					Args []struct {
						S *string `xml:"value>string"`
						B []byte  `xml:"value>base64"`
					} `xml:"params>param"`
				}
				if xml.NewDecoder(r.Body).Decode(&call) != nil {
					t.Error("malformed request")
					return
				}
				switch call.Name {
				case "system.client_version":
					io.WriteString(w, reply("<string>0.9.8</string>"))
				case "system.methodHelp":
					io.WriteString(w, reply("<string/>"))
				case "load.raw":
					if loads.Add(1) != 1 || len(call.Args) != 4 {
						t.Error("unexpected load")
						return
					}
					a := call.Args
					if a[0].S == nil || *a[0].S != "" || string(a[1].B) != base64.StdEncoding.EncodeToString(data) || a[2].S == nil || *a[2].S != "d.directory_base.set="+testRoot+"/"+testAttempt || a[3].S == nil || !strings.HasPrefix(*a[3].S, "d.custom1.set=bonnyread-"+testAttempt+"-") {
						t.Error("load contract mismatch")
						return
					}
					marker.Store(strings.TrimPrefix(*a[3].S, "d.custom1.set="))
					switch tc.name {
					case "refused":
						io.WriteString(w, absentFault)
					case "lost reply":
						conn, _, err := http.NewResponseController(w).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						conn.Close()
					case "malformed reply":
						io.WriteString(w, "<methodResponse>")
					case "service unavailable":
						w.WriteHeader(http.StatusServiceUnavailable)
					case "redirect":
						http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
					default:
						io.WriteString(w, reply("<i4>0</i4>"))
					}
				default:
					if len(call.Args) != 1 || call.Args[0].S == nil || *call.Args[0].S != hash {
						t.Error("wrong target")
						return
					}
					if call.Name == "d.hash" && loads.Load() == 0 {
						switch tc.name {
						case "existing":
							io.WriteString(w, reply("<string>"+hash+"</string>"))
						case "other fault":
							io.WriteString(w, strings.Replace(absentFault, "-501", "-503", 1))
						case "extra fault doc":
							io.WriteString(w, absentFault+"<extra/>")
						default:
							io.WriteString(w, absentFault)
						}
						return
					}
					i := int(idx.Add(1)) - 1
					if tc.name == "still missing" || tc.name == "delayed" && i == 0 {
						if call.Name != "d.custom1" {
							t.Error("unexpected poll")
						}
						io.WriteString(w, absentFault)
						return
					}
					if tc.name == "delayed" {
						i--
					}
					if i >= len(checks) || call.Name != checks[i] {
						t.Errorf("unexpected getter %s", call.Name)
						return
					}
					v := "<i4>0</i4>"
					switch call.Name {
					case "d.hash":
						s := hash
						if tc.name == "wrong hash" {
							s = strings.Repeat("0", 40)
						}
						v = "<string>" + s + "</string>"
					case "d.custom1":
						s := marker.Load().(string)
						if tc.name == "foreign" || tc.name == "replaced" && i > 0 {
							s = "different"
						}
						if tc.name == "empty marker" {
							s = ""
						}
						v = "<string>" + s + "</string>"
					case "d.directory_base":
						s := testRoot + "/" + testAttempt
						if tc.name == "wrong path" {
							s += "/other"
						}
						v = "<string>" + s + "</string>"
					case "d.state", "d.is_active", "d.hashing_failed":
						if (call.Name == "d.state" && tc.name == "started") || (call.Name == "d.is_active" && tc.name == "active") || (call.Name == "d.hashing_failed" && tc.name == "failed setup") {
							v = "<int>1</int>"
						}
					case "d.message":
						v = "<string/>"
						if tc.name == "diagnostic" {
							v = "<string>error</string>"
						}
					}
					io.WriteString(w, reply(v))
				}
			}))
			defer srv.Close()
			c, err := Connect(t.Context(), srv.URL+"/RPC2", "", "")
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			receipt, err := c.AddFilePausedWithReceipt(t.Context(), data, strings.ToLower(hash), testRoot, testAttempt)
			if !errors.Is(err, tc.err) || loads.Load() != tc.loads || idx.Load() != tc.reads {
				t.Fatalf("loads = %d, reads after load = %d, error = %v; want %d, %d, %v", loads.Load(), idx.Load(), err, tc.loads, tc.reads, tc.err)
			}
			if err != nil {
				if receipt != nil {
					t.Fatal("failed add yielded receipt")
				}
				return
			}
			want := Receipt{Hash: strings.ToLower(hash), Marker: marker.Load().(string), AttemptDir: testRoot + "/" + testAttempt}
			if receipt == nil || *receipt != want {
				t.Fatal("receipt differs from acknowledged load")
			}
			// Poll using only evidence restored from storage and a fresh connection.
			encoded, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			var restored Receipt
			if err = json.Unmarshal(encoded, &restored); err != nil {
				t.Fatal(err)
			}
			checkReceiptPolls(t, restored)
		})
	}
}

func TestLoadInputsBeforeIO(t *testing.T) {
	data := []byte("d4:info" + testInfo + "e")
	hash := fmt.Sprintf("%x", sha1.Sum([]byte(testInfo)))
	c := new(Client) // any transport access fails the test
	for _, root := range []string{"/x/../y", "relative", "/root;next", "/root$call", "/root,arg", "/root\nmore", "/x/", "/with space", `/quote"d`, "/brace{x}", `/back\slash`, "/eq=x", strings.Repeat("/a", 1100)} {
		if err := c.AddFilePaused(t.Context(), data, hash, root, testAttempt); err != ErrConfig {
			t.Fatal(err)
		}
	}
	if err := c.AddFilePaused(t.Context(), data, hash, testRoot, "x/y"); err != ErrConfig {
		t.Fatal(err)
	}
	if err := c.AddFilePaused(t.Context(), data, strings.Repeat("f", 40), testRoot, testAttempt); err != metainfo.ErrMismatch {
		t.Fatal(err)
	}
	if err := c.AddFilePaused(t.Context(), []byte("d4:info"+testInfo+"17:libtorrent_resumedee"), hash, testRoot, testAttempt); err != metainfo.ErrInvalid {
		t.Fatal(err)
	}
	for _, s := range []string{"..", "a/b", "a\\b", "C:drive", "a\u0085b"} {
		unsafeInfo := strings.Replace(testInfo, "1:x", fmt.Sprintf("%d:%s", len(s), s), 1)
		if err := c.AddFilePaused(t.Context(), []byte("d4:info"+unsafeInfo+"e"), fmt.Sprintf("%x", sha1.Sum([]byte(unsafeInfo))), testRoot, testAttempt); err != metainfo.ErrInvalid {
			t.Fatal(err)
		}
	}
}

func TestFileLayouts(t *testing.T) {
	const multi = "d5:filesld6:lengthi1e4:pathl3:sub1:xeee4:name3:set12:piece lengthi1e6:pieces20:01234567890123456789e"
	for _, tc := range []struct {
		info  string
		valid bool
	}{
		{multi, true},
		{strings.Replace(multi, "3:sub", "2:..", 1), false},
		{strings.Replace(multi, "4:path", "4:attr1:l4:path", 1), false},
		{strings.Replace(multi, "3:set", "3:set10:name.utf-83:set", 1), false},
		{strings.Replace(testInfo, "4:name", "5:extra1:v4:name", 1), false},
	} {
		payload := []byte("d4:info" + tc.info + "e")
		if got := safeFileLayout(payload); got != tc.valid {
			t.Errorf("layout accepted = %v, want %v", got, tc.valid)
		}
	}
}
