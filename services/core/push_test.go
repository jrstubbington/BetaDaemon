package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"

	webpush "github.com/SherClockHolmes/webpush-go"
	_ "github.com/mattn/go-sqlite3"
)

// mockPushTransport never touches the network: status is chosen per endpoint.
type mockPushTransport struct {
	mu     sync.Mutex
	status map[string]int
	calls  []string
}

func (m *mockPushTransport) Do(req *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u := req.URL.String()
	m.calls = append(m.calls, u)
	code, ok := m.status[u]
	if !ok {
		code = http.StatusCreated
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
}

func newPushTestDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "push.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	for i := 0; i < 2; i++ { // idempotent
		if err := dbschema.ApplyPushSchema(conn); err != nil {
			t.Fatalf("ApplyPushSchema: %v", err)
		}
	}
	return conn
}

func testSub(t *testing.T, endpoint string) pushSubscription {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	enc := base64.RawURLEncoding.EncodeToString
	return pushSubscription{Endpoint: endpoint, P256dh: enc(k.PublicKey().Bytes()), Auth: enc(auth)}
}

func newTestPushService(t *testing.T, tr *mockPushTransport, now time.Time) *pushService {
	t.Helper()
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	return &pushService{
		cfg:    pushConfig{PublicKey: pub, PrivateKey: priv, Subject: "mailto:test@example.com"},
		client: tr,
		now:    func() time.Time { return now },
	}
}

func TestPushConfigDisabledWhenUnset(t *testing.T) {
	t.Setenv("VAPID_PUBLIC_KEY", "")
	t.Setenv("VAPID_PRIVATE_KEY", "")
	t.Setenv("VAPID_SUBJECT", "")
	if loadPushConfigFromEnv().enabled() {
		t.Fatal("expected push disabled with no env")
	}
	s := &pushService{}
	if _, _, err := s.sendToAll(context.Background(), nil, pushPayload{}); err == nil {
		t.Fatal("disabled service must return an error, not panic")
	}
}

func TestSubscriptionStorageUpsertAndDelete(t *testing.T) {
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	sub := testSub(t, "https://push.example/a")
	if err := saveSubscription(conn, sub, "ua1", now); err != nil {
		t.Fatal(err)
	}
	sub2 := sub
	sub2.Auth = "newauth"
	if err := saveSubscription(conn, sub2, "ua2", now); err != nil {
		t.Fatal(err)
	}
	subs, _ := listSubscriptions(conn)
	if len(subs) != 1 || subs[0].Auth != "newauth" {
		t.Fatalf("expected single upserted subscription, got %+v", subs)
	}
	if err := saveSubscription(conn, pushSubscription{Endpoint: "x"}, "", now); err == nil {
		t.Fatal("missing keys must be rejected")
	}
	if removed, _ := deleteSubscription(conn, sub.Endpoint); !removed {
		t.Fatal("expected removal")
	}
	if removed, _ := deleteSubscription(conn, sub.Endpoint); removed {
		t.Fatal("second delete should report not removed")
	}
}

func TestScheduleAndDueAlerts(t *testing.T) {
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	mk := func(eventID int64, typ string, due time.Time) bolusAlert {
		return bolusAlert{BolusEventID: eventID, PlanID: 9, AlertType: typ, DueAt: due, DoseU: 1.5}
	}
	if ok, err := scheduleBolusAlert(conn, mk(1, alertTypeFollowup, now.Add(-time.Minute)), now); err != nil || !ok {
		t.Fatalf("schedule due: %v %v", ok, err)
	}
	if ok, _ := scheduleBolusAlert(conn, mk(1, alertTypeFollowup, now.Add(-time.Minute)), now); ok {
		t.Fatal("duplicate (event,type) must be ignored")
	}
	if _, err := scheduleBolusAlert(conn, mk(2, alertTypeExtendedStart, now.Add(30*time.Minute)), now); err != nil {
		t.Fatal(err)
	}
	if _, err := scheduleBolusAlert(conn, mk(3, "bogus", now), now); err == nil {
		t.Fatal("invalid type must error")
	}
	due, err := dueAlerts(conn, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("want 1 due alert, got %d (%v)", len(due), err)
	}
	if due[0].Message != "Follow-up bolus due: 1.50 U" || due[0].PlanID != 9 {
		t.Fatalf("unexpected alert %+v", due[0])
	}
	later, _ := dueAlerts(conn, now.Add(time.Hour))
	if len(later) != 2 {
		t.Fatalf("want 2 due an hour later, got %d", len(later))
	}
}

func TestDispatchDueSendsMarksSentAndPrunesGone(t *testing.T) {
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	good, gone := testSub(t, "https://push.example/good"), testSub(t, "https://push.example/gone")
	for _, s := range []pushSubscription{good, gone} {
		if err := saveSubscription(conn, s, "ua", now); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = scheduleBolusAlert(conn, bolusAlert{BolusEventID: 1, AlertType: alertTypeFollowup, DueAt: now.Add(-time.Minute), DoseU: 2}, now)
	tr := &mockPushTransport{status: map[string]int{gone.Endpoint: http.StatusGone}}
	svc := newTestPushService(t, tr, now)

	sent, err := svc.dispatchDue(context.Background(), conn)
	if err != nil || sent != 1 {
		t.Fatalf("dispatchDue = %d, %v", sent, err)
	}
	subs, _ := listSubscriptions(conn)
	if len(subs) != 1 || subs[0].Endpoint != good.Endpoint {
		t.Fatalf("410 subscription should be pruned, have %+v", subs)
	}
	var sentAt sql.NullString
	_ = conn.QueryRow("SELECT sent_at FROM bolus_alerts WHERE bolus_event_id = 1").Scan(&sentAt)
	if !sentAt.Valid {
		t.Fatal("sent_at should be set")
	}
	if again, _ := svc.dispatchDue(context.Background(), conn); again != 0 {
		t.Fatal("already-sent alert must not resend")
	}
}

func TestDispatchNoSubscribersKeepsAlertAndStaleExpires(t *testing.T) {
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	_, _ = scheduleBolusAlert(conn, bolusAlert{BolusEventID: 1, AlertType: alertTypeFollowup, DueAt: now.Add(-time.Minute), DoseU: 1}, now)
	_, _ = scheduleBolusAlert(conn, bolusAlert{BolusEventID: 2, AlertType: alertTypeFollowup, DueAt: now.Add(-3 * time.Hour), DoseU: 1}, now)
	svc := newTestPushService(t, &mockPushTransport{}, now)
	if sent, err := svc.dispatchDue(context.Background(), conn); err != nil || sent != 0 {
		t.Fatalf("dispatch = %d, %v", sent, err)
	}
	var unsent, dismissed int
	_ = conn.QueryRow("SELECT COUNT(*) FROM bolus_alerts WHERE sent_at IS NULL AND dismissed_at IS NULL").Scan(&unsent)
	_ = conn.QueryRow("SELECT COUNT(*) FROM bolus_alerts WHERE dismissed_at IS NOT NULL").Scan(&dismissed)
	if unsent != 1 || dismissed != 1 {
		t.Fatalf("want 1 pending + 1 expired, got %d/%d", unsent, dismissed)
	}
}

func TestPushHTTPHandlers(t *testing.T) {
	// disabled service -> 503, never a crash
	pushSvcMu.Lock()
	old := pushSvc
	pushSvc = &pushService{now: time.Now}
	pushSvcMu.Unlock()
	t.Cleanup(func() { pushSvcMu.Lock(); pushSvc = old; pushSvcMu.Unlock() })

	for _, h := range []struct {
		fn     http.HandlerFunc
		method string
	}{{handlePushVAPIDPublicKey, http.MethodGet}, {handlePushTest, http.MethodPost}} {
		rec := httptest.NewRecorder()
		h.fn(rec, httptest.NewRequest(h.method, "/", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled push: got %d want 503", rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	handlePushVAPIDPublicKey(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got %d want 405", rec.Code)
	}
}
