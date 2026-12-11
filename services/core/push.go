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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

	// EnKF/VOI-driven trigger alert types (push_alert_cooldowns.alert_type).
	alertTypeBGCheckDue      = "bg_check_due"
	alertTypeHypoRisk        = "hypo_risk"
	alertTypeSiteChangeDue  = "site_change_due"
	alertTypeUncertaintyHigh = "uncertainty_high"

	// The trigger evaluation pass runs inside the push ticker but at most
	// once per interval; it only reads the cached live EnKF state (never
	// rebuilds it) and is skipped entirely with zero subscribers.
	pushTriggerEvalInterval = 2 * time.Minute
	// Cached live state older than this is treated as unavailable: never
	// alert off a stale EnKF snapshot (staleness guard).
	pushTriggerStateMaxAge = 30 * time.Minute

	// Trigger thresholds. Alerts are observational reminders only.
	hypoRiskEstLowThreshold    = 75.0  // mg/dL EnKF low bound
	uncertaintyHighThresholdPM = 35.0 // mg/dL EnKF half-width
	siteChangeLeadHours        = 6.0  // remind within N hours of the wear cap
)

// Per-trigger cooldowns so a persistent condition (low EnKF bound, wide cone,
// overdue site) cannot re-alert every evaluation pass. Survives pod restarts
// via the push_alert_cooldowns table.
var pushTriggerCooldowns = map[string]time.Duration{
	alertTypeBGCheckDue:      30 * time.Minute,
	alertTypeHypoRisk:        45 * time.Minute,
	alertTypeSiteChangeDue:   12 * time.Hour,
	alertTypeUncertaintyHigh: 3 * time.Hour,
}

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
	// Unix nanos of the last trigger evaluation (dispatcher goroutine only);
	// throttles evaluateTriggers to once per pushTriggerEvalInterval.
	lastTriggerEvalUnix int64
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
					if s.triggerEvalDue() {
						if err := s.evaluateTriggers(ctx, conn); err != nil {
							log.Printf("[Push] trigger eval error: %v", err)
						}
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
//
// Bolus reminders are user-gated (push_preferences.bolus_due) and never
// delivered during quiet hours — they are not hypo-critical, and a late
// "due now" reminder is misleading anyway (stale ones expire via
// pushAlertMaxLateness once the window ends).
func (s *pushService) dispatchDue(ctx context.Context, conn *sql.DB) (int, error) {
	now := s.now()
	prefs, err := loadPushPreferences(conn)
	if err != nil {
		// Preferences are additive: never block reminders on a schema hiccup.
		log.Printf("[Push] failed to load preferences, using defaults: %v", err)
		prefs = defaultPushPreferences()
	}
	if !prefs.BolusDue || inQuietHours(prefs, now, defaultResidualLocation()) {
		return 0, nil
	}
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

// ── preferences ────────────────────────────────────────────────────────────

const pushPreferencesRowID = 1

// pushPreferences mirrors the single-row push_preferences config. Alert
// triggers are observational reminders only — they never alter dosing logic.
type pushPreferences struct {
	BolusDue             bool
	BGCheckDue           bool
	HypoRisk             bool
	SiteChangeDue        bool
	UncertaintyHigh      bool
	QuietHoursEnabled    bool
	QuietStart           string // "HH:MM" local time
	QuietEnd             string // "HH:MM" local time
	HypoBypassQuietHours bool
}

func defaultPushPreferences() pushPreferences {
	return pushPreferences{
		BolusDue:             true,
		BGCheckDue:           true,
		HypoRisk:             true,
		SiteChangeDue:        true,
		UncertaintyHigh:      false,
		QuietHoursEnabled:    true,
		QuietStart:           "23:00",
		QuietEnd:             "07:00",
		HypoBypassQuietHours: true,
	}
}

// loadPushPreferences returns the stored preferences, seeding the single
// config row (and falling back to defaults) so a fresh database behaves like
// a first-time user.
func loadPushPreferences(conn *sql.DB) (pushPreferences, error) {
	p := defaultPushPreferences()
	if conn == nil {
		return p, nil
	}
	if _, err := conn.Exec(`INSERT OR IGNORE INTO push_preferences (id) VALUES (?)`, pushPreferencesRowID); err != nil {
		return p, err
	}
	var bolusDue, bgCheck, hypo, site, unc, quiet, bypass int
	err := conn.QueryRow(`SELECT bolus_due, bg_check_due, hypo_risk, site_change_due, uncertainty_high,
		quiet_hours_enabled, quiet_start, quiet_end, hypo_bypass_quiet_hours
		FROM push_preferences WHERE id = ?`, pushPreferencesRowID).
		Scan(&bolusDue, &bgCheck, &hypo, &site, &unc, &quiet, &p.QuietStart, &p.QuietEnd, &bypass)
	if err != nil {
		if err == sql.ErrNoRows {
			return defaultPushPreferences(), nil
		}
		return p, err
	}
	p.BolusDue = bolusDue != 0
	p.BGCheckDue = bgCheck != 0
	p.HypoRisk = hypo != 0
	p.SiteChangeDue = site != 0
	p.UncertaintyHigh = unc != 0
	p.QuietHoursEnabled = quiet != 0
	p.HypoBypassQuietHours = bypass != 0
	return p, nil
}

func savePushPreferences(conn *sql.DB, p pushPreferences, now time.Time) error {
	if conn == nil {
		return fmt.Errorf("database unavailable")
	}
	_, err := conn.Exec(`INSERT INTO push_preferences
		(id, bolus_due, bg_check_due, hypo_risk, site_change_due, uncertainty_high,
		 quiet_hours_enabled, quiet_start, quiet_end, hypo_bypass_quiet_hours, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			bolus_due = excluded.bolus_due,
			bg_check_due = excluded.bg_check_due,
			hypo_risk = excluded.hypo_risk,
			site_change_due = excluded.site_change_due,
			uncertainty_high = excluded.uncertainty_high,
			quiet_hours_enabled = excluded.quiet_hours_enabled,
			quiet_start = excluded.quiet_start,
			quiet_end = excluded.quiet_end,
			hypo_bypass_quiet_hours = excluded.hypo_bypass_quiet_hours,
			updated_at = excluded.updated_at`,
		pushPreferencesRowID,
		boolToInt(p.BolusDue), boolToInt(p.BGCheckDue), boolToInt(p.HypoRisk), boolToInt(p.SiteChangeDue),
		boolToInt(p.UncertaintyHigh), boolToInt(p.QuietHoursEnabled), p.QuietStart, p.QuietEnd,
		boolToInt(p.HypoBypassQuietHours), dbschema.CanonicalUTC(now))
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ── quiet hours ───────────────────────────────────────────────────────────

// parseHHMM parses "HH:MM" (00:00–23:59) into minutes since local midnight.
func parseHHMM(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	hh, errH := strconv.Atoi(s[:2])
	mm, errM := strconv.Atoi(s[3:])
	if errH != nil || errM != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

// inQuietHours reports whether now (rendered in loc) falls inside the
// configured daily quiet window. Overnight windows (start > end, e.g.
// 23:00→07:00) wrap past midnight; a zero-length window (start == end) is
// disabled. Malformed bounds never suppress alerts.
func inQuietHours(p pushPreferences, now time.Time, loc *time.Location) bool {
	if !p.QuietHoursEnabled {
		return false
	}
	start, okStart := parseHHMM(p.QuietStart)
	end, okEnd := parseHHMM(p.QuietEnd)
	if !okStart || !okEnd || start == end {
		return false
	}
	local := now.In(loc)
	cur := local.Hour()*60 + local.Minute()
	if start < end {
		return cur >= start && cur < end
	}
	return cur >= start || cur < end
}

// ── trigger cooldowns ─────────────────────────────────────────────────────

// cooldownBlocked reports whether alertType fired recently for the same
// context. An empty stored or new context key acts as a wildcard: type-level
// cooldowns (hypo, uncertainty) pass "" so any recent send blocks; keyed
// triggers (bg-check window, site change) compare their context so a
// genuinely new event may fire immediately.
func cooldownBlocked(conn *sql.DB, alertType, contextKey string, now time.Time) bool {
	if conn == nil {
		return false
	}
	var lastSent, storedCtx string
	err := conn.QueryRow(`SELECT last_sent_at, context_key FROM push_alert_cooldowns WHERE alert_type = ?`,
		alertType).Scan(&lastSent, &storedCtx)
	if err != nil {
		return false // no row yet (or table missing on staggered schemas)
	}
	sentAt, err := time.Parse(time.RFC3339Nano, lastSent)
	if err != nil {
		return false
	}
	cooldown, ok := pushTriggerCooldowns[alertType]
	if !ok {
		cooldown = 30 * time.Minute
	}
	if now.Sub(sentAt) < cooldown && (storedCtx == contextKey || storedCtx == "" || contextKey == "") {
		return true
	}
	return false
}

// markCooldownSent upserts the cooldown ledger row after a delivered alert.
func markCooldownSent(conn *sql.DB, alertType, contextKey string, now time.Time) error {
	_, err := conn.Exec(`INSERT INTO push_alert_cooldowns (alert_type, last_sent_at, context_key)
		VALUES (?, ?, ?)
		ON CONFLICT(alert_type) DO UPDATE SET last_sent_at = excluded.last_sent_at, context_key = excluded.context_key`,
		alertType, dbschema.CanonicalUTC(now), contextKey)
	return err
}

// ── EnKF / VOI trigger evaluation ──────────────────────────────────────────

// triggerEvalDue throttles the trigger pass to once per pushTriggerEvalInterval.
func (s *pushService) triggerEvalDue() bool {
	now := s.now()
	last := time.Unix(0, atomic.LoadInt64(&s.lastTriggerEvalUnix))
	if now.Sub(last) < pushTriggerEvalInterval {
		return false
	}
	atomic.StoreInt64(&s.lastTriggerEvalUnix, now.UnixNano())
	return true
}

// latestSiteChangeTimeFromConn returns the most recent site_changes timestamp
// on the given connection, or nil when unknown (no rows, or the table is
// missing on staggered schemas). MDI never logs sites, so nil is normal there.
func latestSiteChangeTimeFromConn(conn *sql.DB) *time.Time {
	if conn == nil {
		return nil
	}
	var tsStr string
	err := conn.QueryRow(`SELECT timestamp FROM site_changes ORDER BY datetime(timestamp) DESC LIMIT 1`).Scan(&tsStr)
	if err != nil {
		return nil
	}
	ts, perr := parseFlexibleTimestamp(tsStr)
	if perr != nil {
		return nil
	}
	return &ts
}

// evaluateTriggers runs one EnKF/VOI-driven alert pass. It stays cheap: the
// cached live state is only read (never rebuilt), and the whole pass is
// skipped when push is disabled, no device is subscribed, or the cached state
// is missing/stale. Alerts are observational reminders only; they never
// alter dosing logic.
func (s *pushService) evaluateTriggers(ctx context.Context, conn *sql.DB) error {
	if !s.cfg.enabled() || conn == nil {
		return nil
	}
	subs, err := listSubscriptions(conn)
	if err != nil {
		return err
	}
	if len(subs) == 0 {
		return nil
	}
	now := s.now()
	prefs, err := loadPushPreferences(conn)
	if err != nil {
		return err
	}
	state, cachedAt := GetCachedCurrentState()
	if state == nil || now.Sub(cachedAt) > pushTriggerStateMaxAge {
		return nil
	}
	quiet := inQuietHours(prefs, now, defaultResidualLocation())

	send := func(alertType, contextKey, title, body string) error {
		delivered, _, err := s.sendToAll(ctx, conn, pushPayload{
			Title: title, Body: body, Tag: "push-" + alertType, URL: "/",
		})
		if err != nil {
			return err
		}
		if delivered > 0 {
			return markCooldownSent(conn, alertType, contextKey, now)
		}
		return nil
	}

	// BG check due: the VOI "Next Check" recommendation is past due and this
	// check window has not been alerted yet (context = suggested time).
	if prefs.BGCheckDue && !quiet && state.NextCheck.SuggestedTime != "" {
		if due, perr := time.Parse(time.RFC3339, state.NextCheck.SuggestedTime); perr == nil && !due.After(now) {
			if !cooldownBlocked(conn, alertTypeBGCheckDue, state.NextCheck.SuggestedTime, now) {
				body := state.NextCheck.Reason
				if body == "" {
					body = "Your scheduled fingerstick check is due now."
				}
				if err := send(alertTypeBGCheckDue, state.NextCheck.SuggestedTime, "BG check due", body); err != nil {
					return err
				}
			}
		}
	}

	// Hypo risk: the EnKF low uncertainty bound is under threshold. This is
	// safety-critical, so it bypasses quiet hours when the user allows it.
	if prefs.HypoRisk && state.EstimatedBGLow != nil && *state.EstimatedBGLow > 0 &&
		*state.EstimatedBGLow < hypoRiskEstLowThreshold && (!quiet || prefs.HypoBypassQuietHours) {
		if !cooldownBlocked(conn, alertTypeHypoRisk, "", now) {
			body := fmt.Sprintf("Low estimate %.0f mg/dL — check your BG.", *state.EstimatedBGLow)
			if err := send(alertTypeHypoRisk, "", "Hypo risk", body); err != nil {
				return err
			}
		}
	}

	// Site age reminder: pump profiles only — MDI (SiteLifeHours == 0) is
	// skipped automatically. Fires within siteChangeLeadHours of the cap.
	if prefs.SiteChangeDue && !quiet {
		if profile := getActivePumpProfile(); siteTrackingEnabled(profile) {
			if lastSite := latestSiteChangeTimeFromConn(conn); lastSite != nil {
				ageH := now.Sub(*lastSite).Hours()
				if ageH >= profile.SiteLifeHours-siteChangeLeadHours {
					contextKey := dbschema.CanonicalUTC(*lastSite)
					if !cooldownBlocked(conn, alertTypeSiteChangeDue, contextKey, now) {
						body := fmt.Sprintf("Infusion site is %.0fh old (wear cap %.0fh) — change it soon.", ageH, profile.SiteLifeHours)
						if err := send(alertTypeSiteChangeDue, contextKey, "Site change due", body); err != nil {
							return err
						}
					}
				}
			}
		}
	}

	// High uncertainty: the EnKF cone half-width is very wide. Always
	// respects quiet hours (a nudge, not a safety alert).
	if prefs.UncertaintyHigh && !quiet && state.UncertaintyPM > uncertaintyHighThresholdPM {
		if !cooldownBlocked(conn, alertTypeUncertaintyHigh, "", now) {
			body := fmt.Sprintf("Forecast uncertainty is ±%.0f mg/dL — a fingerstick would help.", state.UncertaintyPM)
			if err := send(alertTypeUncertaintyHigh, "", "High uncertainty", body); err != nil {
				return err
			}
		}
	}
	return nil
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

// pushPreferencesJSON is the exact wire contract for GET/PUT
// /api/push/preferences (consumed by the Profile → Notifications UI).
type pushPreferencesJSON struct {
	BolusDue             bool   `json:"bolus_due"`
	BGCheckDue           bool   `json:"bg_check_due"`
	HypoRisk            bool   `json:"hypo_risk"`
	SiteChangeDue        bool   `json:"site_change_due"`
	UncertaintyHigh      bool   `json:"uncertainty_high"`
	QuietHoursEnabled    bool   `json:"quiet_hours_enabled"`
	QuietStart           string `json:"quiet_start"`
	QuietEnd             string `json:"quiet_end"`
	HypoBypassQuietHours bool   `json:"hypo_bypass_quiet_hours"`
}

func prefsToJSON(p pushPreferences) pushPreferencesJSON {
	return pushPreferencesJSON{
		BolusDue:             p.BolusDue,
		BGCheckDue:           p.BGCheckDue,
		HypoRisk:            p.HypoRisk,
		SiteChangeDue:        p.SiteChangeDue,
		UncertaintyHigh:      p.UncertaintyHigh,
		QuietHoursEnabled:    p.QuietHoursEnabled,
		QuietStart:           p.QuietStart,
		QuietEnd:             p.QuietEnd,
		HypoBypassQuietHours: p.HypoBypassQuietHours,
	}
}

func prefsFromJSON(req pushPreferencesJSON) pushPreferences {
	return pushPreferences{
		BolusDue:             req.BolusDue,
		BGCheckDue:           req.BGCheckDue,
		HypoRisk:            req.HypoRisk,
		SiteChangeDue:        req.SiteChangeDue,
		UncertaintyHigh:      req.UncertaintyHigh,
		QuietHoursEnabled:    req.QuietHoursEnabled,
		QuietStart:           req.QuietStart,
		QuietEnd:             req.QuietEnd,
		HypoBypassQuietHours: req.HypoBypassQuietHours,
	}
}

// handlePushPreferences serves GET/PUT /api/push/preferences. GET returns the
// stored preferences (seeding defaults on a fresh database); PUT validates the
// quiet-window bounds and persists the full row, echoing the saved state.
func handlePushPreferences(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	conn := getDB()
	if conn == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	if r.Method == http.MethodGet {
		prefs, err := loadPushPreferences(conn)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, prefsToJSON(prefs))
		return
	}
	var req pushPreferencesJSON
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if _, ok := parseHHMM(req.QuietStart); !ok {
		writeJSONError(w, http.StatusBadRequest, "quiet_start must be HH:MM (00:00-23:59)")
		return
	}
	if _, ok := parseHHMM(req.QuietEnd); !ok {
		writeJSONError(w, http.StatusBadRequest, "quiet_end must be HH:MM (00:00-23:59)")
		return
	}
	prefs := prefsFromJSON(req)
	if err := savePushPreferences(conn, prefs, time.Now()); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, prefsToJSON(prefs))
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
