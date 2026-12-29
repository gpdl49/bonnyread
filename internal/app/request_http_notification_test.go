package app_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// sinks is a local webhook receiver with one path for each connection.
type sinks struct {
	*requestServer
	http *httptest.Server
	mu   sync.Mutex
	got  map[string][]string
}

func newSinks(s *requestServer) *sinks {
	k := &sinks{requestServer: s, got: map[string][]string{}}
	k.http = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		k.mu.Lock()
		defer k.mu.Unlock()
		k.got[r.URL.Path[1:]] = append(k.got[r.URL.Path[1:]], string(body))
	}))
	s.Cleanup(k.http.Close)
	return k
}

func (k *sinks) connect(owner caller, name, ownerID, filter string) {
	k.Helper()
	fields := ""
	if ownerID != "" {
		fields = `,"ownerUserId":"` + ownerID + `"`
	}
	k.created(k.send(owner, "POST", "/api/v1/notification-targets", fmt.Sprintf(
		`{"name":%q,"driver":"webhook","urls":["%s/%s"],"subscriptions":[{"eventPattern":"request.fulfilment_failed"%s}]%s}`, name, k.http.URL, name, filter, fields)))
}

// received waits for every delivery, and checks who got the one event since the
// last call and that it says nothing but its request, state and reason.
func (k *sinks) received(request string, state gen.RequestFulfilmentState, reason gen.RequestFulfilmentReason, want ...string) {
	k.Helper()
	for deadline := time.Now().Add(30 * time.Second); k.count(`SELECT COUNT(*) FROM river_job WHERE kind IN ('alerts.tick', 'event:notify.route', 'notify.deliver') AND finalized_at IS NULL`) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			k.Fatal("notifications are still queued")
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	var names, ids []string
	for name, bodies := range k.got {
		names = append(names, name)
		if len(bodies) != 1 {
			k.Fatalf("%s received %d events", name, len(bodies))
		}
		var envelope struct {
			ID, Type string
			Subject  map[string]string
			Data     json.RawMessage
		}
		k.must(json.Unmarshal([]byte(bodies[0]), &envelope))
		var data map[string]any
		k.must(json.Unmarshal(envelope.Data, &data))
		if envelope.Type != "request.fulfilment_failed" || envelope.Subject["kind"] != "request" || envelope.Subject["id"] != request || envelope.Subject["slot"] != "tv-hd" ||
			len(data) != 3 || data["requestId"] != request || data["state"] != string(state) || data["reason"] != string(reason) {
			k.Fatalf("%s received %s", name, bodies[0])
		}
		if err := k.spec.Components.Schemas["NotificationRequestFulfilmentData"].Value.VisitJSON(data); err != nil {
			k.Fatal(err)
		}
		if strings.Contains(bodies[0], k.library) || strings.Contains(bodies[0], "tv-library") || strings.Contains(bodies[0], "Series ") {
			k.Fatalf("the event names the library: %s", bodies[0])
		}
		ids = append(ids, envelope.ID)
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) || len(slices.Compact(ids)) > 1 {
		k.Fatalf("event reached %v, want %v", names, want)
	}
	k.got = map[string][]string{}
}

// requestMail is a loopback SMTP fixture for inspecting the actual email after
// the same notification worker has processed the webhook deliveries.
type requestMail struct {
	*requestServer
	port     int
	messages chan []byte
}

func newRequestMail(s *requestServer) *requestMail {
	s.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	s.must(err)
	m := &requestMail{requestServer: s, port: listener.Addr().(*net.TCPAddr).Port, messages: make(chan []byte, 16)}
	s.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			m.receive(conn)
		}
	}()
	return m
}

func (m *requestMail) receive(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	smtp := textproto.NewConn(conn)
	reply := func(code int, message string) error { return smtp.PrintfLine("%d %s", code, message) }
	if reply(220, "fixture") != nil {
		return
	}
	for {
		line, err := smtp.ReadLine()
		if err != nil {
			return
		}
		command, _, _ := strings.Cut(line, " ")
		switch command {
		case "EHLO", "HELO", "MAIL", "RCPT":
			err = reply(250, "ok")
		case "DATA":
			if reply(354, "send message") != nil {
				return
			}
			data, readErr := smtp.ReadDotBytes()
			if readErr != nil {
				return
			}
			select {
			case m.messages <- data:
			default:
				m.Error("SMTP fixture received too many messages")
			}
			if reply(250, "stored") != nil {
				return
			}
		case "QUIT":
			_ = reply(221, "bye")
			return
		default:
			err = reply(500, "unexpected command")
		}
		if err != nil {
			return
		}
	}
}

func (m *requestMail) connect(owner caller, recipient, ownerID string) {
	m.Helper()
	m.created(m.send(owner, "POST", notificationTargetsPath, fmt.Sprintf(
		`{"driver":"email","name":%q,"ownerUserId":%q,"email":{"host":"127.0.0.1","port":%d,"security":"none","from":"fixture@example.invalid","to":[%q]},`+
			`"subscriptions":[{"eventPattern":%q}],"templates":[{"eventType":%q,"subject":"Action for {{subject.id}}","text":"{{data.requestId}} {{subject.slot}} {{data.state}} {{data.reason}}"}]}`,
		recipient, ownerID, m.port, recipient+"@example.invalid", contract.RequestFulfilmentFailed, contract.RequestFulfilmentFailed)))
}

func (m *requestMail) received(request string, state gen.RequestFulfilmentState, reason gen.RequestFulfilmentReason, want ...string) {
	m.Helper()
	var got []string
	for len(m.messages) > 0 {
		data := <-m.messages
		msg, err := mail.ReadMessage(strings.NewReader(string(data)))
		m.must(err)
		to, err := msg.Header.AddressList("To")
		m.must(err)
		body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
		m.must(err)
		if len(to) != 1 || msg.Header.Get("Subject") != "Action for "+request ||
			msg.Header.Get("X-Bonnyread-Event") != contract.RequestFulfilmentFailed ||
			strings.TrimSpace(string(body)) != fmt.Sprintf("%s tv-hd %s %s", request, state, reason) {
			m.Fatalf("unexpected request email: %s", data)
		}
		got = append(got, strings.TrimSuffix(to[0].Address, "@example.invalid"))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		m.Fatalf("request email went to %v, want %v", got, want)
	}
}

const notificationReplayEnd = `{"resource":"notification-replay-end"}`

// appendReplayMarker records a change that every principal in the test can see.
func (s *requestServer) appendReplayMarker(payload string) string {
	s.Helper()
	txid := "NULL"
	if s.pg {
		txid = "pg_current_xact_id()::text::bigint"
	}
	query := `INSERT INTO events (type, topic, data, created_at, origin_node, txid)
		VALUES ('resource.changed', 'fixture', ?, CURRENT_TIMESTAMP, 'request-http', ` + txid + `)
		RETURNING coalesce(txid, 0), id`
	var cursor store.ChangeCursor
	s.must(s.db.QueryRowContext(s.Context(), store.Bind(s.pg, query), payload).Scan(&cursor.TxID, &cursor.Seq))
	return cursor.String()
}

// stream reads the change stream through the fixture's replay marker.
func (s *requestServer) stream(who caller, after string) string {
	s.Helper()
	ctx, cancel := context.WithCancel(s.Context())
	defer cancel()
	headerTimeout := time.AfterFunc(30*time.Second, cancel)
	defer headerTimeout.Stop()
	r, err := http.NewRequestWithContext(ctx, "GET", s.http.URL+requestMount+"/api/v1/events", nil)
	s.must(err)
	r.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: who.cookie})
	r.Header.Set("Last-Event-ID", after)
	res, err := s.http.Client().Do(r)
	headerTimeout.Stop()
	s.must(err)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		s.Fatalf("stream: status %d", res.StatusCode)
	}

	replayTimeout := time.AfterFunc(30*time.Second, cancel)
	defer replayTimeout.Stop()
	reader := bufio.NewReader(res.Body)
	var body strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			s.Fatalf("stream ended before the replay marker: %v", err)
		}
		if line == "event: reset\n" {
			s.Fatal("stream reset instead of replaying request notifications")
		}
		body.WriteString(line)
		if line == "data: "+notificationReplayEnd+"\n" {
			break
		}
	}
	if !strings.Contains(body.String(), "retry:") {
		s.Fatalf("stream is missing retry: %s", body.String())
	}
	return body.String()
}

func TestRequestNotificationsOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRequestNotificationsOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testRequestNotificationsOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testRequestNotificationsOverHTTP(t *testing.T, database store.DatabaseConfig) {
	s := newRequestServer(t, database)
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	group := func(name, roots string) string {
		return s.created(s.send(owner, "POST", "/api/v1/library-groups", `{"name":"`+name+`","rootFolderIds":[`+roots+`]}`))
	}
	tv, other := group("TV", `"tv-library"`), group("Other", "")
	alice, bob := s.user(owner, "alice", "requester", ""), s.user(owner, "bob", "requester", "")
	mod := s.user(owner, "mod", "manager", "")
	tvMod, otherMod := s.user(owner, "tv-mod", "manager", tv), s.user(owner, "other-mod", "manager", other)

	k := newSinks(s)
	k.connect(owner, "system", "", "")
	k.connect(owner, "errors", "", `,"filter":{"minSeverity":"error"}`)
	k.connect(owner, "alice", alice.id, "")
	k.connect(owner, "bob", bob.id, "")
	k.connect(owner, "mod", mod.id, "")
	k.connect(owner, "mod-own", mod.id, `,"filter":{"ownOnly":true}`)
	k.connect(owner, "tv-mod", tvMod.id, "")
	k.connect(owner, "other-mod", otherMod.id, "")

	mail := newRequestMail(s)
	mail.connect(owner, "alice", alice.id)
	mail.connect(owner, "bob", bob.id)
	mail.connect(owner, "tv-mod", tvMod.id)
	mail.connect(owner, "other-mod", otherMod.id)

	// Start after role setup. Replaying a principal.changed event from setup
	// would close that principal's stream before any request events.
	replayStart := s.appendReplayMarker(`{"resource":"notification-replay-start"}`)

	// The series is placed by its first season, so the second is in TV's scope.
	first, tag := s.request(alice, s.series[0][1])
	s.ok(s.act(mod, first.Id, "approve", tag, ""), 200)
	deferred := func(entity string) string {
		t.Helper()
		row, tag := s.request(alice, entity)
		s.must(os.Rename(s.library, s.library+"-offline"))
		s.ok(s.act(mod, row.Id, "approve", tag, ""), 200)
		s.runJob(row.Id, "scheduled")
		s.progress(alice, row.Id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable)
		s.must(os.Rename(s.library+"-offline", s.library))
		return row.Id
	}
	placed := deferred(s.series[0][2])
	k.received(placed, "", "") // Waiting reaches nobody.
	mail.received(placed, "", "")

	catalog := func(entity, state string) {
		s.exec("UPDATE entities SET catalog_state = ? WHERE id = ?", state, entity)
	}
	catalog(s.series[0][2], "tombstoned")
	for range 3 {
		s.runJob(placed, "scheduled")
	}
	k.received(placed, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonCatalogRemoved, "system", "alice", "mod", "tv-mod")
	mail.received(placed, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonCatalogRemoved, "alice", "tv-mod")

	// Its library moves to the other group, and then the job is given up.
	s.exec("UPDATE library_group_members SET library_group_id = ? WHERE root_folder_id = 'tv-library'", other)
	discard := func(request string) {
		job, _, _ := s.job(request)
		s.exec("UPDATE river_job SET state = 'discarded', attempt = max_attempts, finalized_at = CURRENT_TIMESTAMP WHERE id = ?", job)
	}
	tick := func() {
		s.exec("INSERT INTO river_job (kind, args, max_attempts, queue) VALUES ('alerts.tick', '{}', 3, 'notifications')")
	}
	discard(placed)
	tick()
	k.received(placed, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded, "system", "errors", "alice", "mod", "other-mod")
	mail.received(placed, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded, "alice", "other-mod")
	tick()
	k.received(placed, "", "")
	mail.received(placed, "", "")

	// A retry succeeds without another event.
	catalog(s.series[0][2], "complete")
	s.ok(s.act(mod, placed, "retry", s.progress(mod, placed, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded), ""), 200)
	s.runJob(placed, "completed")
	tick()
	k.received(placed, "", "")
	mail.received(placed, "", "")

	// An unplaced series is in no library group.
	unplaced := deferred(s.series[6][1])
	catalog(s.series[6][1], "tombstoned")
	s.runJob(unplaced, "scheduled")
	k.received(unplaced, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonCatalogRemoved, "system", "alice", "mod")
	mail.received(unplaced, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonCatalogRemoved, "alice")

	// A withdrawal before the next look leaves nothing to report.
	discard(unplaced)
	s.ok(s.act(alice, unplaced, "withdraw", s.progress(alice, unplaced, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded), ""), 200)
	tick()
	k.received(unplaced, "", "")
	mail.received(unplaced, "", "")

	// Append an unscoped change after the request notifications. Each stream
	// must reach it before the test can assert that it saw no request events.
	s.appendReplayMarker(notificationReplayEnd)

	// The events are for connections. The change stream has no scope for them.
	for _, who := range []caller{owner, mod, otherMod} {
		if body := s.stream(who, replayStart); strings.Contains(body, "request.") {
			t.Fatalf("the change stream shows a request: %s", body)
		}
	}
}
