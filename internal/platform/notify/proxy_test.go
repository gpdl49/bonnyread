package notify

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
)

func TestNotificationUsesAssignedProxyOverDefault(t *testing.T) {
	var defaultCalls, explicitCalls atomic.Int32
	newProxy := func(calls *atomic.Int32) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			calls.Add(1)
			if req.Method != http.MethodConnect || req.Host != "receiver.invalid:80" {
				t.Error("unexpected destination for notification proxy")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			conn, stream, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			if _, err := stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
				t.Error(err)
				return
			}
			if err := stream.Flush(); err != nil {
				t.Error(err)
				return
			}
			delivery, err := http.ReadRequest(stream.Reader)
			if err != nil {
				t.Error(err)
				return
			}
			defer delivery.Body.Close()
			payload, err := io.ReadAll(delivery.Body)
			if err != nil || delivery.Method != http.MethodPost || delivery.URL.Path != "/receive" ||
				delivery.Header.Get("X-Bonnyread-Test") != "true" || len(payload) == 0 {
				t.Error("invalid webhook request in proxy tunnel")
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
		}))
		t.Cleanup(server.Close)
		return server
	}
	defaultProxy, explicitProxy := newProxy(&defaultCalls), newProxy(&explicitCalls)
	db, service, _ := openNotificationStore(t, t.TempDir(), Options{})
	ctx := t.Context()
	for _, proxy := range []struct {
		id, url       string
		defaultEgress bool
	}{{"default", defaultProxy.URL, true}, {"explicit", explicitProxy.URL, false}} {
		requireOK(t, db.Catalog.EgressProxy.Create().SetID(proxy.id).SetName(proxy.id).
			SetKind(egressproxy.KindHTTP).SetURL(proxy.url).SetIsDefault(proxy.defaultEgress).
			SetDefaultKinds([]string{"notifications"}).Exec(ctx))
	}
	createWebhook(t, db, "target", "http://receiver.invalid/receive", "")
	target, err := db.Catalog.NotificationTarget.Get(ctx, "target")
	requireOK(t, err)
	for _, proxyID := range []*string{nil, new("explicit")} {
		target.ProxyID = proxyID
		event := contract.NewEnvelope(contract.Test, service.Instance, service.testSource(target, "synthetic"), time.Now())
		result, err := service.send(ctx, target, "synthetic", event, true)
		requireOK(t, err)
		if result.httpStatus != http.StatusNoContent || result.status != notificationdelivery.StatusSent {
			t.Fatalf("notification did not go through proxy: status %s (%d)", result.status, result.httpStatus)
		}
	}
	if defaultCalls.Load() != 1 || explicitCalls.Load() != 1 {
		t.Fatalf("got %d default proxy calls and %d explicit proxy calls", defaultCalls.Load(), explicitCalls.Load())
	}
}
