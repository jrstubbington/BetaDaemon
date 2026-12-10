package main

// Self-contained Web Push (VAPID) alerts for extended / follow-up boluses.
//
// No third-party push account is needed: the browser's own push endpoint is
// used and payloads are encrypted/signed locally with the VAPID keypair from
// VAPID_PUBLIC_KEY / VAPID_PRIVATE_KEY / VAPID_SUBJECT. If any are unset, push
// is disabled (one startup warning) and everything else keeps working.
//
// Alerts are observational reminders only; they never alter dosing logic.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"betadaemon/pkg/dbschema"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	pushTickInterval = 30 * time.Second
	// Alerts missed by more than this (e.g. server down, no subscribers) are
	// expired rather than delivered as a misleading late "due now" reminder.
	pushAlertMaxLateness = 60 * time.Minute

	alertTypeFollowup      = "followup"
	alertTypeExtendedStart = "extended_start"
)

type pushConfig struct {
	PublicKey  string
	PrivateKey string
	Subject    string
}

func (c pushConfig) enabled() bool {
	return c.PublicKey != "" && c.PrivateKey != "" && c.Subject != ""
}

func loadPushConfigFromEnv() pushConfig {
	return pushConfig{
		PublicKey:  strings.TrimSpace(os.Getenv("VAPID_PUBLIC_KEY")),
		PrivateKey: strings.TrimSpace(os.Getenv("VAPID_PRIVATE_KEY")),
		Subject:    strings.TrimSpace(os.Getenv("VAPID_SUBJECT")),
	}
}

// pushHTTPDoer is the transport seam (webpush.HTTPClient); tests inject a mock.
type pushHTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type pushService struct {
	cfg    pushConfig
	client pushHTTPDoer
	now    func() time.Time
}

var (
	pushSvcMu sync.RWMutex
	pushSvc   = &pushService{now: time.Now}
)

func currentPushService() *pushService {
	pushSvcMu.RLock()
	defer pushSvcMu.RUnlock()
	return pushSvc
}

// initPush loads config and logs a single warning if push is disabled.
func initPush() {
	cfg := loadPushConfigFromEnv()
	s := &pushService{
		cfg:    cfg,
		client: &http.Client{Timeout: 15 * time.Second},
		now:    time.Now,
	}
	pushSvcMu.Lock()
	pushSvc = s
	pushSvcMu.Unlock()
	if !cfg.enabled() {
		log.Printf("[Push] VAPID_PUBLIC_KEY / VAPID_PRIVATE_KEY / VAPID_SUBJECT not all set; Web Push alerts are disabled")
	}
}

// StartPushDispatcher runs the due-alert ticker until ctx is cancelled.
func StartPushDispatcher(ctx context.Context) {
	s := currentPushService()
	if !s.cfg.enabled() {
		return
	}
	go func() {
		t := time.NewTicker(pushTickInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if conn := getDB(); conn != nil {
					if _, err := s.dispatchDue(ctx, conn); err != nil {
						log.Printf("[Push] dispatch error: %v", err)
					}
				}
			}
		}
	}()
}

// ── storage ───────────────────────────────────────────────────────────────

type pushSubscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

func saveSubscription(conn *sql.DB, sub pushSubscription, userAgent string, now time.Time) error {
	if sub.Endpoint == "" || sub.P256dh == "" || sub.Auth == "" {
		return fmt.Errorf("endpoint, p256dh and auth are required")
	}
	_, err := conn.Exec(`INSERT INTO push_subscriptions (endpoint, p256dh, auth, user_agent, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET p256dh = excluded.p256dh, auth = excluded.auth, user_agent = excluded.user_agent`,
		sub.Endpoint, sub.P256dh, sub.Auth, userAgent, dbschema.CanonicalUTC(now))
	return err
}

func deleteSubscription(conn *sql.DB, endpoint string) (bool, error) {
	res, err := conn.Exec(`DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func listSubscriptions(conn *sql.DB) ([]pushSubscription, error) {
	rows, err := conn.Query(`SELECT endpoint, p256dh, auth FROM push_subscriptions ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pushSubscription
	for rows.Next() {
		var s pushSubscription
		if err := rows.Scan(&s.Endpoint, &s.P256dh, &s.Auth); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

type bolusAlert struct {
	ID           int64
	BolusEventID int64 // insulin_doses.id; 0 = none
	PlanID       int64 // logbook decision id; 0 = none
	AlertType    string
	DueAt        time.Time
	DoseU        float64
	Message      string
}

func defaultAlertMessage(alertType string, doseU float64) string {
	switch alertType {
	case alertTypeExtendedStart:
		return fmt.Sprintf("Extended bolus starting: %.2f U", doseU)
	default:
		return fmt.Sprintf("Follow-up bolus due: %.2f U", doseU)
	}
}

// scheduleBolusAlert inserts an alert idempotently (same bolus_event_id +
// alert_type is ignored). Returns true if a new row was created.
func scheduleBolusAlert(conn *sql.DB, a bolusAlert, now time.Time) (bool, error) {
	if a.AlertType != alertTypeFollowup && a.AlertType != alertTypeExtendedStart {
		return false, fmt.Errorf("invalid alert type %q", a.AlertType)
	}
	msg := a.Message
	if msg == "" {
		msg = defaultAlertMessage(a.AlertType, a.DoseU)
	}
	var eventID, planID interface{}
	if a.BolusEventID > 0 {
		eventID = a.BolusEventID
	}
	if a.PlanID > 0 {
		planID = a.PlanID
	}
	res, err := conn.Exec(`INSERT OR IGNORE INTO bolus_alerts
		(bolus_event_id, plan_id, alert_type, due_at, dose_u, message, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		eventID, planID, a.AlertType, dbschema.CanonicalUTC(a.DueAt), a.DoseU, msg, dbschema.CanonicalUTC(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// dueAlerts returns unsent, undismissed alerts with due_at <= now, oldest first.
func dueAlerts(conn *sql.DB, now time.Time) ([]bolusAlert, error) {
	rows, err := conn.Query(`SELECT id, COALESCE(bolus_event_id,0), COALESCE(plan_id,0), alert_type, due_at, COALESCE(dose_u,0), message
		FROM bolus_alerts
		WHERE sent_at IS NULL AND dismissed_at IS NULL AND due_at <= ?
		ORDER BY due_at, id`, dbschema.CanonicalUTC(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []bolusAlert
	for rows.Next() {
		var a bolusAlert
		var due string
		if err := rows.Scan(&a.ID, &a.BolusEventID, &a.PlanID, &a.AlertType, &due, &a.DoseU, &a.Message); err != nil {
			return nil, err
		}
		if t, perr := time.Parse(time.RFC3339Nano, due); perr == nil {
			a.DueAt = t
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ── sending ───────────────────────────────────────────────────────────────

type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag,omitempty"`
	URL   string `json:"url,omitempty"`
}

// sendOne delivers to one subscription and returns the HTTP status (0 on
// transport error).
func (s *pushService) sendOne(ctx context.Context, sub pushSubscription, payload []byte) (int, error) {
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys:     webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth},
	}, &webpush.Options{
		HTTPClient:      s.client,
		Subscriber:      s.cfg.Subject,
		VAPIDPublicKey:  s.cfg.PublicKey,
		VAPIDPrivateKey: s.cfg.PrivateKey,
		TTL:             3600,
		Urgency:         webpush.UrgencyHigh,
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

// sendToAll pushes payload to every subscription, deleting those the push
// service reports as gone (404/410). Returns (delivered, pruned).
func (s *pushService) sendToAll(ctx context.Context, conn *sql.DB, p pushPayload) (int, int, error) {
	if !s.cfg.enabled() {
		return 0, 0, fmt.Errorf("push disabled: VAPID keys not configured")
	}
	subs, err := listSubscriptions(conn)
	if err != nil {
		return 0, 0, err
	}
	body, _ := json.Marshal(p)
	delivered, pruned := 0, 0
	for _, sub := range subs {
		status, err := s.sendOne(ctx, sub, body)
		switch {
		case err != nil:
			log.Printf("[Push] send failed: %v", err)
		case status == http.StatusNotFound || status == http.StatusGone:
			if _, derr := deleteSubscription(conn, sub.Endpoint); derr != nil {
				log.Printf("[Push] prune failed: %v", derr)
			} else {
				pruned++
			}
		case status >= 200 && status < 300:
			delivered++
		default:
			log.Printf("[Push] push service returned HTTP %d", status)
		}
	}
	return delivered, pruned, nil
}

// dispatchDue sends every due alert. An alert is marked sent only once at
// least one device accepted it; alerts older than pushAlertMaxLateness are
// dismissed instead. Returns the number of alerts marked sent.
func (s *pushService) dispatchDue(ctx context.Context, conn *sql.DB) (int, error) {
	now := s.now()
	alerts, err := dueAlerts(conn, now)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, a := range alerts {
		if !a.DueAt.IsZero() && now.Sub(a.DueAt) > pushAlertMaxLateness {
			_, _ = conn.Exec(`UPDATE bolus_alerts SET dismissed_at = ? WHERE id = ?`, dbschema.CanonicalUTC(now), a.ID)
			continue
		}
		title := "Follow-up bolus due"
		if a.AlertType == alertTypeExtendedStart {
			title = "Extended bolus starting"
		}
		delivered, _, err := s.sendToAll(ctx, conn, pushPayload{
			Title: title, Body: a.Message, Tag: fmt.Sprintf("bolus-alert-%d", a.ID), URL: "/",
		})
		if err != nil {
			return sent, err
		}
		if delivered > 0 {
			if _, err := conn.Exec(`UPDATE bolus_alerts SET sent_at = ? WHERE id = ?`, dbschema.CanonicalUTC(now), a.ID); err != nil {
				return sent, err
			}
			sent++
		}
	}
	return sent, nil
}

// ── HTTP ──────────────────────────────────────────────────────────────────

func handlePushVAPIDPublicKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s := currentPushService()
	if !s.cfg.enabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "push notifications are not configured")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"public_key": s.cfg.PublicKey})
}

type pushSubscribeRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

func handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	conn := getDB()
	if conn == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	var req pushSubscribeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if r.Method == http.MethodDelete {
		if req.Endpoint == "" {
			writeJSONError(w, http.StatusBadRequest, "endpoint is required")
			return
		}
		removed, err := deleteSubscription(conn, req.Endpoint)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"removed": removed})
		return
	}
	sub := pushSubscription{Endpoint: req.Endpoint, P256dh: req.Keys.P256dh, Auth: req.Keys.Auth}
	if err := saveSubscription(conn, sub, r.UserAgent(), time.Now()); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"subscribed": true})
}

func handlePushTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s := currentPushService()
	if !s.cfg.enabled() {
		writeJSONError(w, http.StatusServiceUnavailable, "push notifications are not configured")
		return
	}
	conn := getDB()
	if conn == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	delivered, pruned, err := s.sendToAll(r.Context(), conn, pushPayload{
		Title: "BetaDaemon test alert",
		Body:  "Bolus alerts are working on this device.",
		Tag:   "bolus-alert-test",
		URL:   "/",
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"delivered": delivered, "pruned": pruned})
}

// scheduleAlertBestEffort wraps scheduleBolusAlert for handlers: failures are
// logged, never surfaced, so logging a bolus can't fail because of alerts.
func scheduleAlertBestEffort(a bolusAlert) {
	conn := getDB()
	if conn == nil {
		return
	}
	now := time.Now()
	if !a.DueAt.After(now) {
		return
	}
	if _, err := scheduleBolusAlert(conn, a, now); err != nil {
		log.Printf("[Push] failed to schedule %s alert: %v", a.AlertType, err)
	}
}
