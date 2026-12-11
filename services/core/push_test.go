package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"betadaemon/pkg/dbschema"
	"betadaemon/pkg/delivery"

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
	// Bolus reminders are now gated by preferences + quiet hours; pin the
	// timezone so 12:00 UTC is deterministically outside 23:00-07:00.
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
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
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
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

// ── preferences ────────────────────────────────────────────────────────────

func TestPushPreferencesStorageDefaultsAndRoundTrip(t *testing.T) {
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	prefs, err := loadPushPreferences(conn)
	if err != nil {
		t.Fatal(err)
	}
	if prefs != defaultPushPreferences() {
		t.Fatalf("fresh DB prefs = %+v, want defaults %+v", prefs, defaultPushPreferences())
	}

	mod := defaultPushPreferences()
	mod.BolusDue = false
	mod.UncertaintyHigh = true
	mod.QuietStart = "22:00"
	mod.QuietEnd = "06:30"
	mod.HypoBypassQuietHours = false
	if err := savePushPreferences(conn, mod, now); err != nil {
		t.Fatal(err)
	}
	got, err := loadPushPreferences(conn)
	if err != nil {
		t.Fatal(err)
	}
	if got != mod {
		t.Fatalf("round-trip = %+v, want %+v", got, mod)
	}
	var rows int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM push_preferences`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("push_preferences rows = %d (err %v), want single config row", rows, err)
	}
}

func TestPushPreferencesHTTPRoundTrip(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	setupTestDB(t)
	if err := dbschema.ApplyPushSchema(getDB()); err != nil {
		t.Fatalf("ApplyPushSchema: %v", err)
	}
	srv := httptest.NewServer(buildAPIMux())
	defer srv.Close()

	// GET on a fresh database returns the defaults with the exact wire keys.
	resp, err := http.Get(srv.URL + "/api/push/preferences")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d, want 200", resp.StatusCode)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"bolus_due", "bg_check_due", "hypo_risk", "site_change_due", "uncertainty_high",
		"quiet_hours_enabled", "quiet_start", "quiet_end", "hypo_bypass_quiet_hours",
	} {
		if _, ok := got[key]; !ok {
			t.Fatalf("GET response missing key %q: %v", key, got)
		}
	}
	if got["bolus_due"] != true || got["bg_check_due"] != true || got["hypo_risk"] != true ||
		got["site_change_due"] != true || got["uncertainty_high"] != false ||
		got["quiet_hours_enabled"] != true || got["quiet_start"] != "23:00" ||
		got["quiet_end"] != "07:00" || got["hypo_bypass_quiet_hours"] != true {
		t.Fatalf("GET defaults = %v", got)
	}

	// PUT persists and echoes the saved state.
	doPut := func(body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPut, srv.URL+"/api/push/preferences", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	putBody := `{"bolus_due":false,"bg_check_due":true,"hypo_risk":true,"site_change_due":true,` +
		`"uncertainty_high":true,"quiet_hours_enabled":true,"quiet_start":"22:00","quiet_end":"06:30",` +
		`"hypo_bypass_quiet_hours":false}`
	putResp := doPut(putBody)
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT = %d, want 200", putResp.StatusCode)
	}
	var echoed pushPreferencesJSON
	if err := json.NewDecoder(putResp.Body).Decode(&echoed); err != nil {
		t.Fatal(err)
	}
	if echoed.BolusDue || !echoed.UncertaintyHigh || echoed.QuietStart != "22:00" ||
		echoed.QuietEnd != "06:30" || echoed.HypoBypassQuietHours {
		t.Fatalf("PUT echo = %+v", echoed)
	}

	// GET reflects the persisted values.
	getResp, err := http.Get(srv.URL + "/api/push/preferences")
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	var reloaded pushPreferencesJSON
	if err := json.NewDecoder(getResp.Body).Decode(&reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded != echoed {
		t.Fatalf("GET after PUT = %+v, want %+v", reloaded, echoed)
	}

	// Invalid quiet-window bounds and bodies are rejected without mutating state.
	badResp := doPut(`{"quiet_start":"9:00","quiet_end":"07:00"}`)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT bad quiet_start = %d, want 400", badResp.StatusCode)
	}
	junkResp := doPut("not json")
	junkResp.Body.Close()
	if junkResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("PUT junk = %d, want 400", junkResp.StatusCode)
	}
	postResp, err := http.Post(srv.URL+"/api/push/preferences", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want 405", postResp.StatusCode)
	}
}

// ── quiet hours ────────────────────────────────────────────────────────────

func TestInQuietHoursWindows(t *testing.T) {
	utc := time.UTC
	night := defaultPushPreferences() // enabled, 23:00 -> 07:00
	at := func(h, m int) time.Time { return time.Date(2026, 12, 10, h, m, 0, 0, utc) }

	for _, tc := range []struct {
		h, m int
		want bool
	}{
		{23, 30, true}, {0, 0, true}, {3, 0, true}, {6, 59, true}, // overnight wrap
		{7, 0, false}, {12, 0, false}, {22, 59, false}, // outside (end exclusive)
	} {
		if got := inQuietHours(night, at(tc.h, tc.m), utc); got != tc.want {
			t.Errorf("inQuietHours(23:00-07:00, %02d:%02d) = %v, want %v", tc.h, tc.m, got, tc.want)
		}
	}

	day := night
	day.QuietStart, day.QuietEnd = "09:00", "17:00"
	for _, tc := range []struct {
		h, m int
		want bool
	}{
		{8, 59, false}, {9, 0, true}, {12, 0, true}, {16, 59, true}, {17, 0, false},
	} {
		if got := inQuietHours(day, at(tc.h, tc.m), utc); got != tc.want {
			t.Errorf("inQuietHours(09:00-17:00, %02d:%02d) = %v, want %v", tc.h, tc.m, got, tc.want)
		}
	}

	off := night
	off.QuietHoursEnabled = false
	if inQuietHours(off, at(23, 30), utc) {
		t.Error("disabled quiet hours must never suppress")
	}
	bad := night
	bad.QuietStart = "9:00" // malformed: never suppress
	if inQuietHours(bad, at(12, 0), utc) {
		t.Error("malformed bounds must never suppress")
	}
	zero := night
	zero.QuietEnd = "23:00" // zero-length window is disabled
	if inQuietHours(zero, at(23, 30), utc) {
		t.Error("zero-length window must never suppress")
	}

	// The window is evaluated in the caller's local timezone.
	loc := time.FixedZone("UTC+2", 2*3600)
	if !inQuietHours(night, at(21, 0), loc) { // 23:00 local: window starts
		t.Error("23:00 local must be inside the quiet window")
	}
	if inQuietHours(night, at(5, 0), loc) { // 07:00 local: window ended
		t.Error("07:00 local must be outside the quiet window")
	}
}

// ── dispatch gating ───────────────────────────────────────────────────────

func TestDispatchDueGatedByBolusPrefAndQuietHours(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := saveSubscription(conn, testSub(t, "https://push.example/a"), "ua", now); err != nil {
		t.Fatal(err)
	}
	_, _ = scheduleBolusAlert(conn, bolusAlert{
		BolusEventID: 1, AlertType: alertTypeFollowup, DueAt: now.Add(-time.Minute), DoseU: 1,
	}, now)
	tr := &mockPushTransport{}
	svc := newTestPushService(t, tr, now)

	// bolus_due=false: nothing sends and the alert stays pending.
	prefs := defaultPushPreferences()
	prefs.BolusDue = false
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if sent, err := svc.dispatchDue(context.Background(), conn); err != nil || sent != 0 {
		t.Fatalf("bolus_due=false dispatch = %d, %v", sent, err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("bolus_due=false must not send, got %d calls", len(tr.calls))
	}

	// bolus_due=true but inside the quiet window: nothing sends.
	prefs = defaultPushPreferences()
	prefs.QuietStart, prefs.QuietEnd = "11:00", "13:00"
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if sent, err := svc.dispatchDue(context.Background(), conn); err != nil || sent != 0 {
		t.Fatalf("quiet-hours dispatch = %d, %v", sent, err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("quiet hours must not send, got %d calls", len(tr.calls))
	}

	// Outside the window: the reminder delivers normally.
	prefs = defaultPushPreferences()
	prefs.QuietStart, prefs.QuietEnd = "13:00", "14:00"
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if sent, err := svc.dispatchDue(context.Background(), conn); err != nil || sent != 1 {
		t.Fatalf("dispatch = %d, %v (want 1)", sent, err)
	}
	if len(tr.calls) != 1 {
		t.Fatalf("expected exactly one delivery, got %d", len(tr.calls))
	}
}

// ── trigger evaluation ─────────────────────────────────────────────────────

// setPushTestCachedState installs a crafted cached live state (same package:
// direct global access) and always restores nil on cleanup.
func setPushTestCachedState(t *testing.T, resp *CurrentStateResponse, at time.Time) {
	t.Helper()
	liveStateMu.Lock()
	cachedLiveState = resp
	cachedLiveStateAt = at
	liveStateMu.Unlock()
	t.Cleanup(func() {
		liveStateMu.Lock()
		cachedLiveState = nil
		cachedLiveStateAt = time.Time{}
		liveStateMu.Unlock()
	})
}

// seedPushSiteChange creates the core site_changes table on a push-only test
// database and logs one site change at siteAt.
func seedPushSiteChange(t *testing.T, conn *sql.DB, siteAt time.Time) {
	t.Helper()
	if _, err := conn.Exec(`CREATE TABLE IF NOT EXISTS site_changes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp TEXT NOT NULL,
		location TEXT NOT NULL DEFAULT '',
		notes TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO site_changes (timestamp, location, notes) VALUES (?, '', '')`,
		siteAt.UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
}

// firedPushCooldowns returns the alert types that delivered (and therefore
// recorded a cooldown row).
func firedPushCooldowns(t *testing.T, conn *sql.DB) map[string]bool {
	t.Helper()
	rows, err := conn.Query(`SELECT alert_type FROM push_alert_cooldowns`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var alertType string
		if err := rows.Scan(&alertType); err != nil {
			t.Fatal(err)
		}
		out[alertType] = true
	}
	return out
}

func triggeringPushState(now time.Time) *CurrentStateResponse {
	estLow := 70.0
	return &CurrentStateResponse{
		Mode:            "cgm",
		EstimatedBGLow:   &estLow, // < 75 mg/dL hypo threshold
		UncertaintyPM:    40,     // > 35 mg/dL cone threshold
		NextCheck:        NextCheck{MinutesFromNow: 0, SuggestedTime: now.Add(-5 * time.Minute).Format(time.RFC3339), Reason: "Check now"},
	}
}

func TestEvaluateTriggersFireAndCooldownDedup(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	resetActiveProfile(t) // default pump profile: 168h site cap
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := saveSubscription(conn, testSub(t, "https://push.example/a"), "ua", now); err != nil {
		t.Fatal(err)
	}
	prefs := defaultPushPreferences()
	prefs.UncertaintyHigh = true
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	seedPushSiteChange(t, conn, now.Add(-165*time.Hour)) // within 6h of the 168h cap
	setPushTestCachedState(t, triggeringPushState(now), now)
	tr := &mockPushTransport{}
	svc := newTestPushService(t, tr, now)

	// All four conditions hold: each trigger delivers exactly once.
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 4 {
		t.Fatalf("want 4 trigger deliveries, got %d", len(tr.calls))
	}
	fired := firedPushCooldowns(t, conn)
	for _, alertType := range []string{
		alertTypeBGCheckDue, alertTypeHypoRisk, alertTypeSiteChangeDue, alertTypeUncertaintyHigh,
	} {
		if !fired[alertType] {
			t.Fatalf("missing cooldown row for %q: %v", alertType, fired)
		}
	}

	// Same conditions immediately again: every trigger is inside its cooldown.
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 4 {
		t.Fatalf("cooldown must suppress repeat sends, got %d total calls", len(tr.calls))
	}

	// 46 minutes later: hypo (45m) and bg-check (30m) cooldowns expired and
	// re-fire; site (12h) and uncertainty (3h) stay blocked. The cached state
	// timestamp is refreshed (same check window) so the staleness guard
	// doesn't skip the pass.
	laterNow := now.Add(46 * time.Minute)
	setPushTestCachedState(t, triggeringPushState(now), laterNow)
	later := newTestPushService(t, tr, laterNow)
	if err := later.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 6 {
		t.Fatalf("want 2 re-fires (6 total), got %d", len(tr.calls))
	}
}

func TestEvaluateTriggersRespectPreferences(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	resetActiveProfile(t)
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := saveSubscription(conn, testSub(t, "https://push.example/a"), "ua", now); err != nil {
		t.Fatal(err)
	}
	seedPushSiteChange(t, conn, now.Add(-165*time.Hour))
	setPushTestCachedState(t, triggeringPushState(now), now)
	tr := &mockPushTransport{}
	svc := newTestPushService(t, tr, now)

	// Every trigger disabled: nothing fires despite all conditions holding.
	prefs := defaultPushPreferences()
	prefs.BGCheckDue, prefs.HypoRisk, prefs.SiteChangeDue = false, false, false
	prefs.UncertaintyHigh = false
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("disabled triggers must stay silent, got %d calls", len(tr.calls))
	}
	if fired := firedPushCooldowns(t, conn); len(fired) != 0 {
		t.Fatalf("disabled triggers must not record cooldowns, got %v", fired)
	}

	// Re-enabling exactly one trigger fires exactly that one.
	prefs.HypoRisk = true
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 1 {
		t.Fatalf("want 1 hypo delivery, got %d", len(tr.calls))
	}
	fired := firedPushCooldowns(t, conn)
	if !fired[alertTypeHypoRisk] || len(fired) != 1 {
		t.Fatalf("cooldown rows = %v, want only %q", fired, alertTypeHypoRisk)
	}
}

func TestSiteChangeTriggerSkippedForMDI(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := saveSubscription(conn, testSub(t, "https://push.example/a"), "ua", now); err != nil {
		t.Fatal(err)
	}
	prefs := defaultPushPreferences()
	prefs.BGCheckDue, prefs.HypoRisk, prefs.UncertaintyHigh = false, false, false
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	setPushTestCachedState(t, &CurrentStateResponse{Mode: "cgm"}, now)
	seedPushSiteChange(t, conn, now.Add(-100*time.Hour))
	tr := &mockPushTransport{}
	svc := newTestPushService(t, tr, now)

	// MDI (SiteLifeHours == 0): site tracking is off, never trigger.
	setActivePumpProfileInMemory(delivery.MDI())
	t.Cleanup(func() { setActivePumpProfileInMemory(delivery.DefaultProfile()) })
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("MDI must never trigger site_change_due, got %d calls", len(tr.calls))
	}

	// Pump profile (168h cap): a 100h site is below the 6h lead — silent.
	resetActiveProfile(t)
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("site below the lead window must stay silent, got %d calls", len(tr.calls))
	}

	// A 165h site is within the lead: fires once. (Clear the younger 100h row
	// first — the trigger reads the LATEST site change.)
	if _, err := conn.Exec(`DELETE FROM site_changes`); err != nil {
		t.Fatal(err)
	}
	seedPushSiteChange(t, conn, now.Add(-165*time.Hour))
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 1 {
		t.Fatalf("want 1 site-change delivery, got %d", len(tr.calls))
	}
	if fired := firedPushCooldowns(t, conn); !fired[alertTypeSiteChangeDue] {
		t.Fatalf("cooldown rows = %v, want %q", fired, alertTypeSiteChangeDue)
	}
}

func TestHypoRiskBypassesQuietHoursWhenAllowed(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 23, 30, 0, 0, time.UTC) // inside 23:00-07:00
	if err := saveSubscription(conn, testSub(t, "https://push.example/a"), "ua", now); err != nil {
		t.Fatal(err)
	}
	setPushTestCachedState(t, triggeringPushState(now), now)
	tr := &mockPushTransport{}
	svc := newTestPushService(t, tr, now)

	// Quiet hours with the bypass off: hypo (and the due bg check) stay silent.
	prefs := defaultPushPreferences()
	prefs.HypoBypassQuietHours = false
	prefs.SiteChangeDue = false
	prefs.UncertaintyHigh = false
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("quiet hours must suppress non-bypass triggers, got %d calls", len(tr.calls))
	}

	// Bypass on: hypo risk is safety-critical and fires during quiet hours.
	prefs.HypoBypassQuietHours = true
	if err := savePushPreferences(conn, prefs, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 1 {
		t.Fatalf("hypo bypass must deliver during quiet hours, got %d calls", len(tr.calls))
	}
	if fired := firedPushCooldowns(t, conn); !fired[alertTypeHypoRisk] {
		t.Fatalf("cooldown rows = %v, want %q", fired, alertTypeHypoRisk)
	}
}

func TestEvaluateTriggersSkippedWithoutSubscribersOrState(t *testing.T) {
	t.Setenv("BETADAEMON_TIMEZONE", "UTC")
	conn := newPushTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	endpoint := "https://push.example/a"
	tr := &mockPushTransport{}
	svc := newTestPushService(t, tr, now)

	// Subscriber but no cached live state: no-op.
	if err := saveSubscription(conn, testSub(t, endpoint), "ua", now); err != nil {
		t.Fatal(err)
	}
	setPushTestCachedState(t, nil, now)
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("no cached state must skip evaluation, got %d calls", len(tr.calls))
	}

	// Cached state but zero subscribers: no-op (and no cooldown rows).
	setPushTestCachedState(t, triggeringPushState(now), now)
	if removed, err := deleteSubscription(conn, endpoint); err != nil || !removed {
		t.Fatalf("deleteSubscription = %v, %v", removed, err)
	}
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("zero subscribers must skip evaluation, got %d calls", len(tr.calls))
	}

	// Stale cached state (older than the staleness guard): no-op.
	if err := saveSubscription(conn, testSub(t, endpoint), "ua", now); err != nil {
		t.Fatal(err)
	}
	setPushTestCachedState(t, triggeringPushState(now), now.Add(-time.Hour))
	if err := svc.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("stale cached state must skip evaluation, got %d calls", len(tr.calls))
	}

	// Push disabled: no-op even with a fresh state and a subscriber.
	setPushTestCachedState(t, triggeringPushState(now), now)
	disabled := &pushService{cfg: pushConfig{}, client: tr, now: func() time.Time { return now }}
	if err := disabled.evaluateTriggers(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if len(tr.calls) != 0 {
		t.Fatalf("disabled push must skip evaluation, got %d calls", len(tr.calls))
	}
}
