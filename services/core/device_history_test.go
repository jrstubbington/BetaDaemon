package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"betadaemon/core/mpc"
	"betadaemon/pkg/delivery"
	"betadaemon/pkg/glucose"
)

func resetDeviceState(t *testing.T) {
	t.Helper()
	reset := func() {
		setActivePumpProfileInMemory(delivery.DefaultProfile())
		setActiveCGMMetadata(glucose.DefaultCGM())
		setActiveSensorPresetID("")
		setDeviceTimeline(&DeviceTimeline{})
	}
	t.Cleanup(reset)
	reset()
}

func doDevicesRequest(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	buildAPIMux().ServeHTTP(rec, req)
	return rec
}

// Omnipod 5 + Fiasp + Libre 2 is the seed; Tandem + NovoLog + G7 takes over at X.
func seedSwitch(t *testing.T) (switchAt time.Time) {
	t.Helper()
	setupTestDB(t)
	resetDeviceState(t)
	omni := delivery.Omnipod5()
	setActivePumpProfileInMemory(omni)
	setActiveSensorPresetID(glucose.SensorPresetLibre2)
	m, _ := glucose.SensorPresetByID(glucose.SensorPresetLibre2)
	setActiveCGMMetadata(m)

	switchAt = time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	_, err := appendDeviceTransition(getDB(), DeviceTransitionRequest{
		PumpPreset: "tandem-t-slim", Formulation: "novolog",
		SensorPresetID: glucose.SensorPresetDexcomG7,
		EffectiveFrom:  switchAt.Format(time.RFC3339), Notes: "switched",
	}, switchAt.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return switchAt
}

func TestActiveDevicesAtAcrossSwitchBoundary(t *testing.T) {
	x := seedSwitch(t)

	before := ActiveDevicesAt(x.Add(-time.Hour))
	if before.Pump.Name != "omnipod-5" || before.Formulation.Name != "fiasp" || before.SensorPresetID != glucose.SensorPresetLibre2 {
		t.Fatalf("before switch want omnipod-5/fiasp/libre_2, got %s/%s/%s", before.Pump.Name, before.Formulation.Name, before.SensorPresetID)
	}
	if before.Sensor.CadenceMin != 15 {
		t.Fatalf("Libre 2 cadence = %v, want 15", before.Sensor.CadenceMin)
	}
	after := ActiveDevicesAt(x.Add(time.Hour))
	if after.Pump.Name != "tandem-t-slim" || after.Formulation.Name != "novolog" || after.SensorPresetID != glucose.SensorPresetDexcomG7 {
		t.Fatalf("after switch want tandem-t-slim/novolog/dexcom_g7, got %s/%s/%s", after.Pump.Name, after.Formulation.Name, after.SensorPresetID)
	}
	if after.Pump.Formulation.Name != "novolog" || after.Sensor.WarmupMin != 30 {
		t.Fatalf("after-switch profile/sensor not carried: %+v", after)
	}
	// Exactly at the boundary the new devices apply.
	if got := ActiveDevicesAt(x).Pump.Name; got != "tandem-t-slim" {
		t.Fatalf("at boundary got %s", got)
	}
	// Long before any record falls back to the earliest (seed) record.
	if got := ActiveDevicesAt(x.AddDate(-5, 0, 0)).Pump.Name; got != "omnipod-5" {
		t.Fatalf("pre-history fallback got %s", got)
	}
	// The live in-memory state follows "now" (after the switch).
	if getActivePumpProfile().Name != "tandem-t-slim" || getActivePumpProfile().Formulation.Name != "novolog" {
		t.Fatalf("active pump not updated: %+v", getActivePumpProfile())
	}
	if getActiveCGMMetadata().WarmupMin != 30 {
		t.Fatalf("activeCGM not wired from sensor preset: %+v", getActiveCGMMetadata())
	}
}

func TestDeviceTimelineEmptyFallsBackToCurrent(t *testing.T) {
	resetDeviceState(t)
	setActivePumpProfileInMemory(delivery.MDI())
	got := (&DeviceTimeline{}).At(time.Now())
	if got.Pump.Name != "mdi" || got.Formulation != delivery.Fiasp() {
		t.Fatalf("empty timeline fallback = %+v", got)
	}
}

func TestDeviceHistoryReloadOnStartupActivatesSensor(t *testing.T) {
	seedSwitch(t)
	// Simulate a restart: wipe memory, reload from the DB.
	setActivePumpProfileInMemory(delivery.DefaultProfile())
	setActiveCGMMetadata(glucose.DefaultCGM())
	setDeviceTimeline(&DeviceTimeline{})
	initDeviceHistory(getDB())
	if getActivePumpProfile().Name != "tandem-t-slim" {
		t.Fatalf("pump after reload = %s", getActivePumpProfile().Name)
	}
	if m := getActiveCGMMetadata(); m.LifeHours != 252 || m.TauMin != 6 {
		t.Fatalf("G7 preset not activated on startup: %+v", m)
	}
	if getDeviceTimeline().Len() != 2 {
		t.Fatalf("timeline len = %d, want 2 (seed + switch)", getDeviceTimeline().Len())
	}
}

func TestDeviceTransitionInvalidatesOptCache(t *testing.T) {
	setupTestDB(t)
	resetDeviceState(t)
	doseHistoryMu.Lock()
	lastCacheKey = "stale-key"
	doseHistoryMu.Unlock()

	if _, err := appendDeviceTransition(getDB(), DeviceTransitionRequest{
		PumpPreset: "mdi", Formulation: "humalog", SensorPresetID: glucose.SensorPresetLibre3,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doseHistoryMu.Lock()
	key := lastCacheKey
	doseHistoryMu.Unlock()
	if key != "" {
		t.Fatalf("optimizer cache not invalidated, key=%q", key)
	}
}

func TestDevicesAPIRoundTrip(t *testing.T) {
	setupTestDB(t)
	resetDeviceState(t)

	// Legacy endpoint stays backward compatible (bare PumpProfile).
	rec := doDevicesRequest(t, http.MethodGet, "/api/pump/profile", "")
	var legacy delivery.PumpProfile
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &legacy) != nil || legacy != delivery.DefaultProfile() {
		t.Fatalf("legacy GET broken: %d %s", rec.Code, rec.Body.String())
	}

	// History before any change shows the synthesized initial configuration.
	rec = doDevicesRequest(t, http.MethodGet, "/api/devices/history", "")
	var hist struct {
		History []deviceHistoryItem `json:"history"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &hist) != nil || len(hist.History) != 1 || !hist.History[0].IsSeed {
		t.Fatalf("initial history: %d %s", rec.Code, rec.Body.String())
	}

	rec = doDevicesRequest(t, http.MethodPut, "/api/devices/profile",
		`{"pump_preset":"omnipod-5","formulation":"fiasp","sensor_preset_id":"libre_2","notes":"new pod"}`)
	if rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	var put devicesProfileResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &put)
	if put.PumpPreset != "omnipod-5" || put.SensorPresetID != "libre_2" || put.Sensor.CadenceMin != 15 || put.Pump.BolusStepU != 0.05 {
		t.Fatalf("PUT response: %+v", put)
	}

	rec = doDevicesRequest(t, http.MethodGet, "/api/devices/profile", "")
	var got devicesProfileResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.PumpPreset != "omnipod-5" || got.EffectiveFrom == "" || got.Notes != "new pod" {
		t.Fatalf("GET profile: %+v", got)
	}

	// Legacy endpoint reflects the new pump immediately (bolus step etc.).
	rec = doDevicesRequest(t, http.MethodGet, "/api/pump/profile", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &legacy)
	if legacy.Name != "omnipod-5" {
		t.Fatalf("legacy GET after PUT: %+v", legacy)
	}

	rec = doDevicesRequest(t, http.MethodGet, "/api/devices/history", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &hist)
	if len(hist.History) != 2 || !hist.History[0].IsSeed || hist.History[0].PumpPreset != "default" ||
		hist.History[1].PumpPreset != "omnipod-5" || !hist.History[1].Active || hist.History[0].Active {
		t.Fatalf("history after PUT: %+v", hist.History)
	}
}

func TestDevicesAPIValidationAndFutureDating(t *testing.T) {
	setupTestDB(t)
	resetDeviceState(t)
	for _, body := range []string{
		`{"pump_preset":"nope","formulation":"fiasp","sensor_preset_id":""}`,
		`{"pump_preset":"mdi","formulation":"nope","sensor_preset_id":""}`,
		`{"pump_preset":"mdi","formulation":"fiasp","sensor_preset_id":"nope"}`,
		`{"pump_preset":"mdi","formulation":"fiasp","sensor_preset_id":"","effective_from":"garbage"}`,
		`not json`,
	} {
		if rec := doDevicesRequest(t, http.MethodPut, "/api/devices/profile", body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %s: code %d, want 400", body, rec.Code)
		}
	}
	if rec := doDevicesRequest(t, http.MethodPost, "/api/devices/profile", "{}"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST code %d", rec.Code)
	}
	// A future-dated switch must not change the live configuration yet.
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	rec := doDevicesRequest(t, http.MethodPut, "/api/devices/profile",
		`{"pump_preset":"mdi","formulation":"humalog","sensor_preset_id":"","effective_from":"`+future+`"}`)
	if rec.Code != 200 {
		t.Fatalf("future PUT: %d %s", rec.Code, rec.Body.String())
	}
	if getActivePumpProfile().Name != "default" {
		t.Fatalf("future-dated switch applied early: %s", getActivePumpProfile().Name)
	}
	if ActiveDevicesAt(time.Now().Add(72*time.Hour)).Pump.Name != "mdi" {
		t.Fatalf("future lookup should resolve to mdi")
	}
}

func TestSensorMetaForUsesHistoricalSensor(t *testing.T) {
	x := seedSwitch(t)
	pre := sensorMetaFor("cgm", ActiveDevicesAt(x.Add(-time.Hour)))
	post := sensorMetaFor("cgm", ActiveDevicesAt(x.Add(time.Hour)))
	if pre.CadenceScale() != 3 || post.CadenceScale() != 1 {
		t.Fatalf("cadence scales pre=%v post=%v, want 3 and 1", pre.CadenceScale(), post.CadenceScale())
	}
	if bgm := sensorMetaFor(glucose.SourceFingerstick, ActiveDevicesAt(x)); bgm.Kind != glucose.KindBGM {
		t.Fatalf("fingerstick must keep BGM meta, got %+v", bgm)
	}
}

func TestFilterHistoryToDeviceEpoch(t *testing.T) {
	x := seedSwitch(t)
	mk := func(ts time.Time) mpc.TimeStep { return mpc.TimeStep{Timestamp: ts.Format("2006-01-02 15:04:05")} }
	steps := []mpc.TimeStep{mk(x.Add(-2 * time.Hour)), mk(x.Add(-time.Minute)), mk(x), mk(x.Add(time.Hour))}
	got := filterHistoryToDeviceEpoch(steps, getDeviceTimeline(), x.Add(2*time.Hour))
	if len(got) != 2 {
		t.Fatalf("kept %d steps, want 2 (>= switch only)", len(got))
	}
	// No switch recorded => untouched.
	if out := filterHistoryToDeviceEpoch(steps, &DeviceTimeline{}, time.Now()); len(out) != len(steps) {
		t.Fatalf("empty timeline must not filter")
	}
}

func TestDexcomG715DayAPIRoundTripAndTrackingCap(t *testing.T) {
	setupTestDB(t)
	resetDeviceState(t)

	if got := trackedSensorAgeCapHours(glucose.DefaultCGM()); got != 360.0 {
		t.Fatalf("DefaultCGM tracking cap = %v, want 360", got)
	}
	if got := trackedSensorAgeCapHours(glucose.PresetDexcomG715Day()); got != 558.0 {
		t.Fatalf("G7 15-day tracking cap = %v, want 558 (1.5 * 372)", got)
	}

	rec := doDevicesRequest(t, http.MethodPut, "/api/devices/profile",
		`{"pump_preset":"omnipod-5","formulation":"fiasp","sensor_preset_id":"dexcom_g7_15d","notes":"15-day sensor"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT dexcom_g7_15d: %d %s", rec.Code, rec.Body.String())
	}
	var put devicesProfileResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &put); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	if put.SensorPresetID != glucose.SensorPresetDexcomG715Day || put.Sensor.LifeHours != 372 || put.Sensor.WarmupMin != 30 || put.Sensor.CadenceMin != 5 {
		t.Fatalf("PUT response mismatch: %+v", put)
	}

	rec = doDevicesRequest(t, http.MethodGet, "/api/devices/profile", "")
	var got devicesProfileResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if got.SensorPresetID != glucose.SensorPresetDexcomG715Day || got.Sensor.LifeHours != 372 {
		t.Fatalf("GET response mismatch: %+v", got)
	}

	// Simulate restart and confirm reload restores the 15-day sensor preset.
	setActiveCGMMetadata(glucose.DefaultCGM())
	setActiveSensorPresetID("")
	setDeviceTimeline(&DeviceTimeline{})
	initDeviceHistory(getDB())
	if m := getActiveCGMMetadata(); m.LifeHours != 372 || m.WarmupMin != 30 || m.CadenceMin != 5 {
		t.Fatalf("reload did not restore dexcom_g7_15d: %+v", m)
	}
	if getActiveSensorPresetID() != glucose.SensorPresetDexcomG715Day {
		t.Fatalf("reload preset id = %q, want %q", getActiveSensorPresetID(), glucose.SensorPresetDexcomG715Day)
	}
}
