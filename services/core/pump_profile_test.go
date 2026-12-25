package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"betadaemon/core/filter"
	"betadaemon/pkg/delivery"
)

func resetActiveProfile(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { setActivePumpProfileInMemory(delivery.DefaultProfile()) })
	setActivePumpProfileInMemory(delivery.DefaultProfile())
}

func TestPumpProfileDefaultFallbackAndPersistence(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()

	// Nothing stored => DefaultProfile().
	if p := LoadActivePumpProfile(conn); p != delivery.DefaultProfile() {
		t.Fatalf("expected DefaultProfile fallback, got %+v", p)
	}

	// Persist MDI, drop the in-memory copy, reload.
	if err := SaveActivePumpProfile(conn, delivery.MDI()); err != nil {
		t.Fatalf("save: %v", err)
	}
	setActivePumpProfileInMemory(delivery.DefaultProfile())
	if p := LoadActivePumpProfile(conn); p != delivery.MDI() {
		t.Fatalf("reloaded profile = %+v, want MDI", p)
	}
	// Idempotent schema + upsert (single row).
	if err := SaveActivePumpProfile(conn, delivery.Omnipod5()); err != nil {
		t.Fatalf("second save: %v", err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pump_profile`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("pump_profile rows = %d (err %v), want 1", n, err)
	}
	if getActivePumpProfile() != delivery.Omnipod5() {
		t.Fatalf("active profile not updated after save")
	}

	// Corrupt stored JSON falls back to the default.
	if _, err := conn.Exec(`UPDATE pump_profile SET profile_json = 'not json' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if p := LoadActivePumpProfile(conn); p != delivery.DefaultProfile() {
		t.Fatalf("corrupt row should fall back to default, got %+v", p)
	}
}

func TestGetPumpProfileEndpoint(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	setActivePumpProfileInMemory(delivery.MDI())

	srv := httptest.NewServer(buildAPIMux())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/pump/profile")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var got delivery.PumpProfile
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got != delivery.MDI() {
		t.Fatalf("decoded profile = %+v, want MDI", got)
	}

	post, err := http.Post(srv.URL+"/api/pump/profile", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer post.Body.Close()
	if post.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", post.StatusCode)
	}
}

func TestResolveDeliveryModeForProfile(t *testing.T) {
	def := delivery.DefaultProfile()
	cases := []struct {
		name      string
		requested string
		sensor    string
		profile   delivery.PumpProfile
		want      string
	}{
		// DefaultProfile must reproduce the legacy resolver exactly.
		{"default cgm", "", "cgm", def, "split_bolus"},
		{"default fingerstick", "", "fingerstick", def, "extended_wave"},
		{"default explicit extended in cgm", "extended_wave", "cgm", def, "extended_wave"},
		{"default explicit split in fingerstick", "split_bolus", "fingerstick", def, "split_bolus"},
		// MDI never gets extended waves, even when requested.
		{"mdi fingerstick", "", "fingerstick", delivery.MDI(), "split_bolus"},
		{"mdi explicit extended", "extended_wave", "cgm", delivery.MDI(), "split_bolus"},
		// Omnipod 5: an explicit extended_wave request is honored even in CGM
		// (automated) mode — the user switches the pod to Manual Mode for the
		// meal — while the CGM default still picks the split bolus.
		{"omnipod cgm explicit extended", "extended_wave", "cgm", delivery.Omnipod5(), "extended_wave"},
		{"omnipod cgm default", "", "cgm", delivery.Omnipod5(), "split_bolus"},
		{"omnipod fingerstick", "", "fingerstick", delivery.Omnipod5(), "extended_wave"},
		// Tandem keeps extended in auto mode.
		{"tandem cgm explicit extended", "extended_wave", "cgm", delivery.TandemTSlim(), "extended_wave"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDeliveryModeForProfile(tc.requested, tc.sensor, tc.profile); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if tc.profile == def {
				if legacy := resolveDeliveryMode(tc.requested, tc.sensor); legacy != tc.want {
					t.Fatalf("legacy resolver drifted: %q", legacy)
				}
			}
		})
	}
}

func TestInsulinRowsCarryFormulationAndDeliveryMode(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	// Legacy row (no metadata) keeps the empty-string defaults.
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, ?, ?)`, base.Add(-time.Hour), 2.0, "rapid"); err != nil {
		t.Fatal(err)
	}
	idDefault, err := LogInsulinWithDurationID(base, 3.0, "rapid", 0)
	if err != nil {
		t.Fatal(err)
	}
	setActivePumpProfileInMemory(delivery.MDI())
	idMDI, err := LogInsulinWithDurationID(base.Add(time.Minute), 3.0, "rapid", 0)
	if err != nil {
		t.Fatal(err)
	}

	read := func(id int64) (string, string) {
		var f, m string
		if err := conn.QueryRow(`SELECT formulation, delivery_mode FROM insulin_doses WHERE id = ?`, id).Scan(&f, &m); err != nil {
			t.Fatal(err)
		}
		return f, m
	}
	if f, m := read(1); f != "" || m != "" {
		t.Fatalf("legacy row metadata = (%q,%q), want empty", f, m)
	}
	if f, m := read(idDefault); f != "fiasp" || m != string(delivery.ModalityPatchPump) {
		t.Fatalf("default-profile row = (%q,%q)", f, m)
	}
	if f, m := read(idMDI); f != "fiasp" || m != string(delivery.ModalityMDI) {
		t.Fatalf("mdi row = (%q,%q)", f, m)
	}
}

func TestInsertInsulinDoseRowFallsBackOnLegacySchema(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()
	if _, err := conn.Exec(`DROP TABLE insulin_doses`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TABLE insulin_doses (id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp DATETIME NOT NULL, units REAL NOT NULL, type TEXT NOT NULL, duration_min INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := insertInsulinDoseRow(conn, time.Now().UTC(), 1.5, "rapid", 0); err != nil {
		t.Fatalf("legacy-schema insert should fall back, got %v", err)
	}
}

func TestDeduplicateBolusesKeepsMDIInjections(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	mk := func(off time.Duration, mode string) rawBolusEvent {
		return rawBolusEvent{ts: t0.Add(off), units: 4.0, kind: "rapid", deliveryMode: mode}
	}
	// Legacy/pump behaviour unchanged: near-identical doses collapse.
	if got := deduplicateBoluses([]rawBolusEvent{mk(0, ""), mk(time.Minute, "")}); len(got) != 1 {
		t.Fatalf("legacy dedupe broke: %d rows", len(got))
	}
	if got := deduplicateBoluses([]rawBolusEvent{mk(0, "patch_pump"), mk(time.Minute, "")}); len(got) != 1 {
		t.Fatalf("pump+legacy dedupe broke: %d rows", len(got))
	}
	// MDI doses are never collapsed.
	if got := deduplicateBoluses([]rawBolusEvent{mk(0, "mdi"), mk(time.Minute, "mdi")}); len(got) != 2 {
		t.Fatalf("mdi doses should both survive, got %d", len(got))
	}
	if got := deduplicateBoluses([]rawBolusEvent{mk(0, ""), mk(time.Minute, "mdi")}); len(got) != 2 {
		t.Fatalf("mdi vs glooko echo should both survive, got %d", len(got))
	}
}

func TestQueryReportBolusesReadsDeliveryMode(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()
	setActivePumpProfileInMemory(delivery.MDI())
	ts := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if _, err := LogInsulinWithDurationID(ts, 4, "rapid", 0); err != nil {
		t.Fatal(err)
	}
	ev := queryReportBoluses(conn, "2026-12-01 00:00:00", "2026-12-02 00:00:00", time.UTC)
	if len(ev) != 1 || ev[0].deliveryMode != "mdi" {
		t.Fatalf("events = %+v", ev)
	}
}

func TestOccludedSiteWordingAndTrackingFlags(t *testing.T) {
	// Plan step 2.12: the inspect hint follows the profile's site kind —
	// patch pumps (default profile, Omnipod 5) name the pod; tube pumps
	// (Tandem t:slim) name the infusion set/cannula.
	noun, hint := occlusionWording(delivery.DefaultProfile())
	if noun != "infusion site occlusion" || hint != "pod" {
		t.Fatalf("patch pump wording changed: %q / %q", noun, hint)
	}
	if _, hint := occlusionWording(delivery.Omnipod5()); hint != "pod" {
		t.Fatalf("omnipod hint = %q, want pod", hint)
	}
	if _, hint := occlusionWording(delivery.TandemTSlim()); hint != "infusion set/cannula" {
		t.Fatalf("tube pump hint = %q, want infusion set/cannula", hint)
	}
	noun, hint = occlusionWording(delivery.MDI())
	if strings.Contains(strings.ToLower(noun+hint), "pod") || strings.Contains(strings.ToLower(noun+hint), "cannula") {
		t.Fatalf("MDI wording must not reference a pod/cannula: %q / %q", noun, hint)
	}
	if siteTrackingEnabled(delivery.MDI()) || !siteTrackingEnabled(delivery.DefaultProfile()) {
		t.Fatal("site tracking flag wrong")
	}
	// Exclusion reasons remain valid regardless of profile.
	for _, r := range []string{"site_leak", "occlusion"} {
		if got, err := NormalizeExclusionReason(r); err != nil || got != r {
			t.Fatalf("reason %q rejected: %v", r, err)
		}
	}
}

// TestFingerstickSiteCopyPerProfile locks the profile-driven fingerstick
// guidance wording (plan step 2.12): pump profiles keep the historical
// "infusion site" / "infusion site/pod" copy byte-for-byte, tube pumps name
// the infusion set/cannula, and MDI refers to injection sites.
func TestFingerstickSiteCopyPerProfile(t *testing.T) {
	if got := fingerstickSiteNoun(delivery.DefaultProfile()); got != "infusion site" {
		t.Fatalf("default site noun = %q, want infusion site", got)
	}
	if got := fingerstickSiteNoun(delivery.TandemTSlim()); got != "infusion site" {
		t.Fatalf("tube pump site noun = %q, want infusion site", got)
	}
	if got := fingerstickSiteNoun(delivery.MDI()); got != "injection sites" {
		t.Fatalf("MDI site noun = %q, want injection sites", got)
	}
	if got := occlusionSitePhrase(delivery.DefaultProfile()); got != "infusion site/pod" {
		t.Fatalf("default occlusion phrase = %q, want infusion site/pod", got)
	}
	if got := occlusionSitePhrase(delivery.Omnipod5()); got != "infusion site/pod" {
		t.Fatalf("omnipod occlusion phrase = %q, want infusion site/pod", got)
	}
	if got := occlusionSitePhrase(delivery.TandemTSlim()); got != "infusion set/cannula" {
		t.Fatalf("tube pump occlusion phrase = %q, want infusion set/cannula", got)
	}
	if got := occlusionSitePhrase(delivery.MDI()); got != "" {
		t.Fatalf("MDI occlusion phrase = %q, want empty (omitted)", got)
	}
}

func TestAdvanceSiteChangesSkippedForMDI(t *testing.T) {
	resetActiveProfile(t)
	build := func() *filter.EnKF {
		e := filter.NewEnKF(80, 1.0, 360, 120, nil, true)
		for _, sm := range e.Models {
			sm.SiteAgeHours = 50
		}
		return e
	}
	changes := []time.Time{time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	upTo := changes[0].Add(time.Minute)

	e := build()
	idx := 0
	advanceSiteChangesUpTo(e, changes, &idx, upTo)
	if idx != 1 || e.Models[0].SiteAgeHours != 0 {
		t.Fatalf("default profile: idx=%d siteAge=%v (want reset)", idx, e.Models[0].SiteAgeHours)
	}

	setActivePumpProfileInMemory(delivery.MDI())
	e = build()
	idx = 0
	advanceSiteChangesUpTo(e, changes, &idx, upTo)
	if idx != 1 || e.Models[0].SiteAgeHours != 50 {
		t.Fatalf("MDI profile: idx=%d siteAge=%v (want untouched)", idx, e.Models[0].SiteAgeHours)
	}
}

func TestAutoBasalEnabledRule(t *testing.T) {
	d := delivery.DefaultProfile()
	if !filter.AutoBasalEnabled(d.SupportsAutoBasal, "cgm") || filter.AutoBasalEnabled(d.SupportsAutoBasal, "fingerstick") {
		t.Fatal("default profile must reproduce mode == \"cgm\"")
	}
	if filter.AutoBasalEnabled(delivery.MDI().SupportsAutoBasal, "cgm") {
		t.Fatal("MDI must never enable auto-basal")
	}
	e := filter.NewEnKF(80, 1.0, 360, 120, nil, filter.AutoBasalEnabled(delivery.MDI().SupportsAutoBasal, "cgm"))
	if e.Models[0].EnableAutoBasal {
		t.Fatal("EnableAutoBasal should be false for MDI")
	}
}

func TestBolusCRUDWritesAndRoundTripsFormulationAndDeliveryMode(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()

	fixedNow := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNow })

	// Seed a BG reading so ReplayFromAffectedTimestamp succeeds after CRUD mutations.
	if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, 125, 'Flat', 'cgm')`,
		fixedNow.Add(-5*time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(buildAPIMux())
	defer srv.Close()

	// 1. Default profile: POST /api/boluses without metadata stamps active profile.
	setActivePumpProfileInMemory(delivery.MDI())
	resp, err := http.Post(srv.URL+"/api/boluses", "application/json",
		strings.NewReader(fmt.Sprintf(`{"timestamp":%q,"units":3.5,"type":"rapid"}`, fixedNow.Add(-10*time.Minute).Format(time.RFC3339))))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/boluses status = %d, want 201", resp.StatusCode)
	}
	var created struct {
		ID    int               `json:"id"`
		Bolus InsulinDoseRecord `json:"bolus"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Bolus.Formulation != "fiasp" || created.Bolus.DeliveryMode != string(delivery.ModalityMDI) {
		t.Fatalf("created bolus metadata = (%q, %q), want (fiasp, mdi)", created.Bolus.Formulation, created.Bolus.DeliveryMode)
	}

	// 2. Explicit override via POST /api/boluses.
	resp2, err := http.Post(srv.URL+"/api/boluses", "application/json",
		strings.NewReader(fmt.Sprintf(`{"timestamp":%q,"units":2.0,"type":"rapid","formulation":"novolog","delivery_mode":"tube_pump"}`, fixedNow.Add(-8*time.Minute).Format(time.RFC3339))))
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("second POST /api/boluses status = %d, want 201", resp2.StatusCode)
	}
	var created2 struct {
		ID    int               `json:"id"`
		Bolus InsulinDoseRecord `json:"bolus"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&created2); err != nil {
		t.Fatal(err)
	}
	if created2.Bolus.Formulation != "novolog" || created2.Bolus.DeliveryMode != "tube_pump" {
		t.Fatalf("override bolus metadata = (%q, %q), want (novolog, tube_pump)", created2.Bolus.Formulation, created2.Bolus.DeliveryMode)
	}

	// 3. PUT /api/boluses/{id} without metadata fields preserves existing formulation/delivery_mode.
	putReq, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/boluses/%d", srv.URL, created2.ID),
		strings.NewReader(`{"units":2.5}`))
	if err != nil {
		t.Fatal(err)
	}
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/boluses/%d status = %d, want 200", created2.ID, putResp.StatusCode)
	}
	var updated struct {
		Bolus InsulinDoseRecord `json:"bolus"`
	}
	if err := json.NewDecoder(putResp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	if updated.Bolus.Units != 2.5 || updated.Bolus.Formulation != "novolog" || updated.Bolus.DeliveryMode != "tube_pump" {
		t.Fatalf("updated bolus = %+v, want units=2.5 formulation=novolog delivery_mode=tube_pump", updated.Bolus)
	}
}

func TestHistoryAndFutureSchedulePreserveCloseMDIDoses(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()

	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Two close MDI doses (1 min apart, identical 4.0U) must NOT be collapsed.
	setActivePumpProfileInMemory(delivery.MDI())
	if _, err := LogInsulinWithDurationID(base, 4.0, "rapid", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := LogInsulinWithDurationID(base.Add(time.Minute), 4.0, "rapid", 0); err != nil {
		t.Fatal(err)
	}
	if sum := queryDeduplicatedBolusSum(conn, base.Add(-time.Minute), base.Add(10*time.Minute)); math.Abs(sum-8.0) > 1e-6 {
		t.Fatalf("MDI queryDeduplicatedBolusSum = %.2f, want 8.0", sum)
	}
	sched, _ := QueryFutureSchedule(conn, base.Add(-time.Minute), base.Add(-time.Minute), 60)
	if len(sched.Boluses) != 2 {
		t.Fatalf("MDI QueryFutureSchedule boluses = %d, want 2", len(sched.Boluses))
	}

	// Legacy/pump echoes (1 min apart, identical 4.0U) still collapse to 1 dose.
	tLegacy := base.Add(2 * time.Hour)
	if _, err := conn.Exec(`INSERT INTO insulin_doses (timestamp, units, type) VALUES (?, 4.0, 'rapid'), (?, 4.0, 'deliveredBolus')`,
		tLegacy.Format("2006-01-02 15:04:05"), tLegacy.Add(time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	if sum := queryDeduplicatedBolusSum(conn, tLegacy.Add(-time.Minute), tLegacy.Add(10*time.Minute)); math.Abs(sum-4.0) > 1e-6 {
		t.Fatalf("legacy queryDeduplicatedBolusSum = %.2f, want 4.0", sum)
	}
	schedLegacy, _ := QueryFutureSchedule(conn, tLegacy.Add(-time.Minute), tLegacy.Add(-time.Minute), 60)
	if len(schedLegacy.Boluses) != 1 {
		t.Fatalf("legacy QueryFutureSchedule boluses = %d, want 1", len(schedLegacy.Boluses))
	}
}

func TestLiveSnapshotAndRunOptimizationWithMDIProfile(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()

	fixedNow := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNow })

	// Seed dense CGM readings and a recent site_changes row.
	for m := 120; m >= 5; m -= 5 {
		ts := fixedNow.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05")
		if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, 140.0, 'Flat', 'cgm')`, ts); err != nil {
			t.Fatal(err)
		}
	}
	if err := LogSiteChange(fixedNow.Add(-24*time.Hour), "Abdomen", "Old pod log"); err != nil {
		t.Fatal(err)
	}

	// Activate MDI profile (SupportsAutoBasal=false, SupportsExtended=false, SiteLifeHours=0, BolusStepU=0.5).
	if err := SaveActivePumpProfile(conn, delivery.MDI()); err != nil {
		t.Fatal(err)
	}

	snap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot: %v", err)
	}
	if snap.Mode != "cgm" {
		t.Fatalf("snap.Mode = %q, want cgm", snap.Mode)
	}
	if snap.EnKF.Models[0].EnableAutoBasal {
		t.Fatal("MDI snapshot must have EnableAutoBasal=false even in CGM mode")
	}
	if snap.EnKF.Models[0].SiteAgeHours != 0 {
		t.Fatalf("MDI snapshot SiteAgeHours = %v, want 0 (site tracking disabled)", snap.EnKF.Models[0].SiteAgeHours)
	}

	// Verify RunOptimization selects split_bolus (no extended waves) and snaps doses to 0.5U even if extended_wave requested.
	optResp, err := RunOptimization(OptimizeRequest{
		Weight:        81.87,
		CarbsG:        60,
		FatG:          25,
		ProteinG:      20,
		GlycemicIndex: 60,
		DeliveryMode:  "extended_wave",
	})
	if err != nil {
		t.Fatalf("RunOptimization under MDI: %v", err)
	}
	if len(optResp.DoseSchedule.ExtendedWaves) != 0 {
		t.Fatalf("MDI RunOptimization emitted extended waves: %+v", optResp.DoseSchedule.ExtendedWaves)
	}
	if optResp.DoseSchedule.TotalUnits() <= 0 {
		t.Fatalf("MDI RunOptimization expected positive bolus for 60g meal, got %.2f", optResp.DoseSchedule.TotalUnits())
	}
	for _, b := range optResp.DoseSchedule.Boluses {
		if b.Units <= 0 {
			continue
		}
		steps := b.Units / 0.5
		if math.Abs(steps-math.Round(steps)) > 1e-6 {
			t.Errorf("MDI bolus %.4fU is not a multiple of 0.5U", b.Units)
		}
	}

	// Verify meter HI occlusion text under MDI contains no pod/cannula references.
	if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, 600.0, 'HI', 'fingerstick_hi')`,
		fixedNow.Add(-time.Minute).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	hiSnap, err := BuildLiveEnKFSnapshot(81.87, nil, fixedNow)
	if err != nil {
		t.Fatalf("BuildLiveEnKFSnapshot HI: %v", err)
	}
	state, err := computeCurrentStateFromSnapshotWithLoc(hiSnap, time.UTC)
	if err != nil {
		t.Fatalf("computeCurrentStateFromSnapshotWithLoc: %v", err)
	}
	if !state.SiteOcclusionSuspected {
		t.Fatal("expected SiteOcclusionSuspected=true on meter HI")
	}
	lower := strings.ToLower(state.OcclusionReason)
	if strings.Contains(lower, "pod") || strings.Contains(lower, "cannula") {
		t.Fatalf("MDI HI occlusion reason must not reference pod/cannula: %q", state.OcclusionReason)
	}
}

// TestRunOptimizationHonorsExtendedWaveUnderOmnipod5 pins the Manual Mode
// override: an explicit extended_wave request under the Omnipod 5 profile
// (whose Automated Mode cannot deliver extended boluses) must reach the
// multi-wave optimizer instead of being silently downgraded to a split
// bolus. The user switches the pod to Manual Mode for heavy meals, so the
// app must never assume automated mode is always active.
func TestRunOptimizationHonorsExtendedWaveUnderOmnipod5(t *testing.T) {
	setupTestDB(t)
	resetActiveProfile(t)
	conn := getDB()

	fixedNow := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	origNow := nowUTC
	nowUTC = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowUTC = origNow })

	// Dense CGM readings (automated-mode conditions) plus a programmed basal.
	for m := 120; m >= 5; m -= 5 {
		ts := fixedNow.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05")
		if _, err := conn.Exec(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, 150.0, 'Flat', 'cgm')`, ts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, 1.0)`,
		fixedNow.Add(-4*time.Hour).Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}

	if err := SaveActivePumpProfile(conn, delivery.Omnipod5()); err != nil {
		t.Fatalf("SaveActivePumpProfile(Omnipod5): %v", err)
	}

	// Heavy high-fat meal: the classic extended-wave use case.
	optResp, err := RunOptimization(OptimizeRequest{
		Weight:        81.87,
		CarbsG:        204,
		FatG:          81,
		ProteinG:      56,
		GlycemicIndex: 60,
		DeliveryMode:  "extended_wave",
	})
	if err != nil {
		t.Fatalf("RunOptimization under Omnipod 5: %v", err)
	}
	if optResp.DeliveryMode != "extended_wave" {
		t.Fatalf("delivery_mode = %q, want extended_wave (explicit request must not be downgraded to split_bolus)", optResp.DeliveryMode)
	}
	// With ManualDuringExtendedWaves, AutoBasal only suspends during an active
	// extended wave, so the multi-wave optimizer may legitimately choose either
	// an extended wave or a multi-bolus ("FU ...") plan that keeps AutoBasal active.
	if len(optResp.DoseSchedule.ExtendedWaves) == 0 && len(optResp.DoseSchedule.Boluses) < 2 && !strings.Contains(optResp.ScheduleBreakdown, "FU ") {
		t.Fatalf("expected the multi-wave optimizer to emit an extended wave or follow-up bolus under ManualDuringExtendedWaves, breakdown %q, schedule %+v", optResp.ScheduleBreakdown, optResp.DoseSchedule)
	}
}
