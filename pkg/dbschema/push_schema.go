package dbschema

import "database/sql"

// Web Push (VAPID) tables. Additive and idempotent only: CREATE ... IF NOT
// EXISTS, never dropping or altering existing objects. Timestamps are written
// through CanonicalUTC (fixed-width, trailing Z) so lexicographic comparison
// is chronological.
const PushSchemaDDL = `
CREATE TABLE IF NOT EXISTS push_subscriptions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS bolus_alerts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    bolus_event_id INTEGER,
    plan_id INTEGER,
    alert_type TEXT NOT NULL CHECK (alert_type IN ('followup','extended_start')),
    due_at TEXT NOT NULL,
    dose_u REAL,
    message TEXT NOT NULL DEFAULT '',
    sent_at TEXT,
    dismissed_at TEXT,
    created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_bolus_alerts_due
    ON bolus_alerts(due_at) WHERE sent_at IS NULL AND dismissed_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_bolus_alerts_event_type
    ON bolus_alerts(bolus_event_id, alert_type) WHERE bolus_event_id IS NOT NULL;

-- Single-row user notification preferences (id pinned to 1). Booleans are
-- stored as 0/1; quiet_start/quiet_end are "HH:MM" local-time window bounds.
CREATE TABLE IF NOT EXISTS push_preferences (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    bolus_due INTEGER NOT NULL DEFAULT 1,
    bg_check_due INTEGER NOT NULL DEFAULT 1,
    hypo_risk INTEGER NOT NULL DEFAULT 1,
    site_change_due INTEGER NOT NULL DEFAULT 1,
    uncertainty_high INTEGER NOT NULL DEFAULT 0,
    quiet_hours_enabled INTEGER NOT NULL DEFAULT 1,
    quiet_start TEXT NOT NULL DEFAULT '23:00',
    quiet_end TEXT NOT NULL DEFAULT '07:00',
    hypo_bypass_quiet_hours INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL DEFAULT ''
);

-- Per-alert-type cooldown ledger so a persistent condition (low EnKF bound,
-- wide cone, overdue site) cannot re-fire every dispatcher tick, surviving
-- pod restarts. context_key distinguishes "this event" (check window, site
-- change) from type-level cooldowns (empty string).
CREATE TABLE IF NOT EXISTS push_alert_cooldowns (
    alert_type TEXT PRIMARY KEY,
    last_sent_at TEXT NOT NULL,
    context_key TEXT NOT NULL DEFAULT ''
);
`

// ApplyPushSchema creates the Web Push tables if missing. Safe to call on
// every startup from any service, in any order.
func ApplyPushSchema(conn *sql.DB) error {
	_, err := conn.Exec(PushSchemaDDL)
	return err
}
