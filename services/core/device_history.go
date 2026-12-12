package main

// Dated device history (Profile → Devices).
//
// The pump profile, rapid-insulin formulation and CGM sensor preset are
// recorded as an append-only list of dated transitions in the device_history
// table (pkg/dbschema). ActiveDevicesAt(t) answers "what hardware/insulin was
// in use at time t", so historical replay, EnKF calibration and physiology
// discovery never evaluate an old window with today's device (e.g. Omnipod 5 +
// Fiasp before a switch, Tandem + NovoLog after).
//
// Fallbacks (keep pre-existing behavior bit-identical):
//   - empty history  → the current in-memory pump profile / CGM metadata;
//   - t before the first record → the earliest record.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"betadaemon/pkg/dbschema"
	"betadaemon/pkg/delivery"
	"betadaemon/core/mpc"
	"betadaemon/core/optimizer"
	"betadaemon/pkg/glucose"
)

// ActiveDevices is the device/insulin/sensor configuration in force at a time.
type ActiveDevices struct {
	Pump           delivery.PumpProfile
	Formulation    delivery.Formulation
	Sensor         glucose.SensorMetadata
	SensorPresetID string
	EffectiveFrom  time.Time
	Notes          string
}

// CGMMeta returns the metadata to use for CGM observations: the sensor when it
// is a CGM, otherwise (fingerstick-only) the service default CGM metadata.
func (d ActiveDevices) CGMMeta() glucose.SensorMetadata {
	if d.Sensor.Kind == glucose.KindCGM {
		return d.Sensor
	}
	return glucose.DefaultCGM()
}

// signature identifies the calibration-relevant configuration; notes-only or
// repeated saves do not count as a device switch.
func (d ActiveDevices) signature() string {
	return fmt.Sprintf("%s|%s|%t|%s|%s", d.Pump.Name, d.Pump.Modality, d.Pump.SupportsAutoBasal, d.Formulation.Name, d.SensorPresetID)
}

type deviceEntry struct {
	ActiveDevices
	ID     int64
	IsSeed bool
	Stored time.Time // created_at
}

// DeviceTimeline is an immutable, chronologically sorted device history.
type DeviceTimeline struct {
	entries []deviceEntry
}

// Len reports the number of stored transitions.
func (tl *DeviceTimeline) Len() int {
	if tl == nil {
		return 0
	}
	return len(tl.entries)
}

// At returns the devices active at t. An empty timeline yields the current
// in-memory configuration; a t before the first record yields the earliest one.
func (tl *DeviceTimeline) At(t time.Time) ActiveDevices {
	if tl == nil || len(tl.entries) == 0 {
		return currentActiveDevices()
	}
	// First index with effective_from > t.
	i := sort.Search(len(tl.entries), func(i int) bool { return tl.entries[i].EffectiveFrom.After(t) })
	if i == 0 {
		return tl.entries[0].ActiveDevices
	}
	return tl.entries[i-1].ActiveDevices
}

// LastSwitchAtOrBefore returns the effective time of the most recent
// calibration-relevant device switch at or before t (pump, auto-basal,
// formulation or sensor changed versus the preceding record). ok is false when
// no switch has occurred.
func (tl *DeviceTimeline) LastSwitchAtOrBefore(t time.Time) (time.Time, bool) {
	if tl == nil {
		return time.Time{}, false
	}
	var last time.Time
	found := false
	for i := 1; i < len(tl.entries); i++ {
		e := tl.entries[i]
		if e.EffectiveFrom.After(t) {
			break
		}
		if e.signature() != tl.entries[i-1].signature() {
			last, found = e.EffectiveFrom, true
		}
	}
	return last, found
}

var (
	deviceTimelineMu sync.RWMutex
	deviceTimeline   = &DeviceTimeline{}

	activeSensorPresetMu sync.RWMutex
	activeSensorPreset   string

	deviceAppendMu sync.Mutex
)

func getDeviceTimeline() *DeviceTimeline {
	deviceTimelineMu.RLock()
	defer deviceTimelineMu.RUnlock()
	return deviceTimeline
}

func setDeviceTimeline(tl *DeviceTimeline) {
	deviceTimelineMu.Lock()
	deviceTimeline = tl
	deviceTimelineMu.Unlock()
}

func getActiveSensorPresetID() string {
	activeSensorPresetMu.RLock()
	defer activeSensorPresetMu.RUnlock()
	return activeSensorPreset
}

func setActiveSensorPresetID(id string) {
	activeSensorPresetMu.Lock()
	activeSensorPreset = id
	activeSensorPresetMu.Unlock()
}

// currentActiveDevices snapshots the in-memory configuration.
func currentActiveDevices() ActiveDevices {
	p := getActivePumpProfile()
	return ActiveDevices{
		Pump:           p,
		Formulation:    p.Formulation,
		Sensor:         getActiveCGMMetadata(),
		SensorPresetID: getActiveSensorPresetID(),
	}
}

// ActiveDevicesAt returns the pump profile, formulation and sensor metadata in
// force at t using the process-wide timeline loaded from the database.
func ActiveDevicesAt(t time.Time) ActiveDevices {
	return getDeviceTimeline().At(t)
}

// applyActiveDevices makes d the in-memory configuration (pump + formulation,
// CGM sensor metadata and preset id).
func applyActiveDevices(d ActiveDevices) {
	p := d.Pump
	p.Formulation = d.Formulation
	setActivePumpProfileInMemory(p)
	setActiveCGMMetadata(d.CGMMeta())
	setActiveSensorPresetID(d.SensorPresetID)
}

// loadDeviceTimeline reads the stored history from conn. A missing table,
// query error or empty history returns an empty timeline (callers then fall
// back to the in-memory configuration).
func loadDeviceTimeline(conn *sql.DB) *DeviceTimeline {
	if conn == nil {
		return &DeviceTimeline{}
	}
	rows, err := dbschema.ListDeviceHistory(conn)
	if err != nil {
		return &DeviceTimeline{}
	}
	tl := &DeviceTimeline{}
	for _, r := range rows {
		var p delivery.PumpProfile
		if err := json.Unmarshal([]byte(r.PumpProfileJSON), &p); err != nil || p == (delivery.PumpProfile{}) {
			log.Printf("[Devices] skipping corrupt device_history row %d", r.ID)
			continue
		}
		f := p.Formulation
		if named, ok := delivery.FormulationByName(r.Formulation); ok {
			f = named
		}
		p.Formulation = f
		sensor, ok := glucose.SensorPresetByID(r.SensorPresetID)
		if !ok {
			sensor = glucose.DefaultCGM()
		}
		tl.entries = append(tl.entries, deviceEntry{
			ActiveDevices: ActiveDevices{
				Pump: p, Formulation: f, Sensor: sensor,
				SensorPresetID: r.SensorPresetID, EffectiveFrom: r.EffectiveFrom, Notes: r.Notes,
			},
			ID: r.ID, IsSeed: r.IsSeed, Stored: r.CreatedAt,
		})
	}
	return tl
}

// initDeviceHistory loads the timeline at startup and, when history exists,
// activates the devices in force now (pump, formulation, CGM sensor preset).
// With no history the in-memory defaults/legacy pump_profile row are untouched.
func initDeviceHistory(conn *sql.DB) {
	if err := dbschema.ApplyDeviceHistorySchema(conn); err != nil {
		log.Printf("[Devices] schema init failed (device history unavailable): %v", err)
		setDeviceTimeline(&DeviceTimeline{})
		return
	}
	tl := loadDeviceTimeline(conn)
	setDeviceTimeline(tl)
	if tl.Len() > 0 {
		applyActiveDevices(tl.At(time.Now()))
	}
}

// DeviceTransitionRequest is the PUT /api/devices/profile body.
type DeviceTransitionRequest struct {
	PumpPreset     string `json:"pump_preset"`
	Formulation    string `json:"formulation"`
	SensorPresetID string `json:"sensor_preset_id"`
	EffectiveFrom  string `json:"effective_from,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

// appendDeviceTransition validates and appends a dated transition, seeding the
// history from the current configuration when empty, then refreshes the
// timeline, the active in-memory configuration and the optimizer caches.
func appendDeviceTransition(conn *sql.DB, req DeviceTransitionRequest, now time.Time) (ActiveDevices, error) {
	if conn == nil {
		return ActiveDevices{}, fmt.Errorf("database unavailable")
	}
	pump, ok := delivery.ProfileByName(req.PumpPreset)
	if !ok {
		return ActiveDevices{}, fmt.Errorf("unknown pump_preset %q", req.PumpPreset)
	}
	form, ok := delivery.FormulationByName(req.Formulation)
	if !ok {
		return ActiveDevices{}, fmt.Errorf("unknown formulation %q", req.Formulation)
	}
	if _, ok := glucose.SensorPresetByID(req.SensorPresetID); !ok {
		return ActiveDevices{}, fmt.Errorf("unknown sensor_preset_id %q", req.SensorPresetID)
	}
	eff := now.UTC()
	if s := strings.TrimSpace(req.EffectiveFrom); s != "" {
		t, err := parseFlexibleTimestamp(s)
		if err != nil {
			return ActiveDevices{}, fmt.Errorf("invalid effective_from: %w", err)
		}
		eff = t.UTC()
	}
	pump.Formulation = form
	raw, err := json.Marshal(pump)
	if err != nil {
		return ActiveDevices{}, err
	}

	deviceAppendMu.Lock()
	defer deviceAppendMu.Unlock()

	if err := dbschema.ApplyDeviceHistorySchema(conn); err != nil {
		return ActiveDevices{}, err
	}
	existing, err := dbschema.ListDeviceHistory(conn)
	if err != nil {
		return ActiveDevices{}, err
	}
	if len(existing) == 0 {
		cur := currentActiveDevices()
		cur.Pump.Formulation = cur.Formulation
		seedRaw, err := json.Marshal(cur.Pump)
		if err != nil {
			return ActiveDevices{}, err
		}
		if _, err := dbschema.InsertDeviceHistory(conn, dbschema.DeviceHistoryRow{
			EffectiveFrom: time.Unix(0, 0).UTC(), PumpProfileJSON: string(seedRaw),
			Formulation: cur.Formulation.Name, SensorPresetID: cur.SensorPresetID,
			Notes: "Initial configuration", IsSeed: true, CreatedAt: now,
		}); err != nil {
			return ActiveDevices{}, err
		}
	}
	if _, err := dbschema.InsertDeviceHistory(conn, dbschema.DeviceHistoryRow{
		EffectiveFrom: eff, PumpProfileJSON: string(raw), Formulation: form.Name,
		SensorPresetID: req.SensorPresetID, Notes: strings.TrimSpace(req.Notes), CreatedAt: now,
	}); err != nil {
		return ActiveDevices{}, err
	}

	tl := loadDeviceTimeline(conn)
	setDeviceTimeline(tl)
	active := tl.At(now)
	applyActiveDevices(active)
	// Keep the legacy single-row pump_profile in sync for backward compatibility.
	if err := ensurePumpProfileSchema(conn); err == nil {
		if apRaw, err := json.Marshal(getActivePumpProfile()); err == nil {
			_, _ = conn.Exec(`INSERT INTO pump_profile (id, profile_json, updated_at) VALUES (1, ?, CURRENT_TIMESTAMP)
				ON CONFLICT(id) DO UPDATE SET profile_json = excluded.profile_json, updated_at = CURRENT_TIMESTAMP`, string(apRaw))
		}
	}
	invalidateOptCache()
	return active, nil
}

// filterHistoryToDeviceEpoch drops calibration time steps that predate the
// most recent device switch (pump / formulation / sensor) so physiology
// discovery never fits a mixture of devices. With no switch it returns the
// input unchanged.
func filterHistoryToDeviceEpoch(history []mpc.TimeStep, tl *DeviceTimeline, now time.Time) []mpc.TimeStep {
	cut, ok := tl.LastSwitchAtOrBefore(now)
	if !ok {
		return history
	}
	out := make([]mpc.TimeStep, 0, len(history))
	for _, s := range history {
		ts, err := parseFlexibleTimestamp(s.Timestamp)
		if err != nil || !ts.Before(cut) {
			out = append(out, s)
		}
	}
	return out
}

// filterWindowsToDeviceEpoch drops calibration windows that start before the
// most recent device switch.
func filterWindowsToDeviceEpoch(wins []optimizer.CalibrationWindow, tl *DeviceTimeline, now time.Time) []optimizer.CalibrationWindow {
	cut, ok := tl.LastSwitchAtOrBefore(now)
	if !ok {
		return wins
	}
	out := make([]optimizer.CalibrationWindow, 0, len(wins))
	for _, w := range wins {
		if len(w.Context) == 0 {
			out = append(out, w)
			continue
		}
		ts, err := parseFlexibleTimestamp(w.Context[0].Timestamp)
		if err != nil || !ts.Before(cut) {
			out = append(out, w)
		}
	}
	return out
}

// ── API ────────────────────────────────────────────────────────────────

type sensorJSON struct {
	Kind       string  `json:"kind"`
	Provider   string  `json:"provider"`
	CadenceMin float64 `json:"cadence_min"`
	LifeHours  float64 `json:"life_hours"`
	WarmupMin  float64 `json:"warmup_min"`
	TauMin     float64 `json:"tau_min"`
}

func sensorToJSON(m glucose.SensorMetadata) sensorJSON {
	return sensorJSON{string(m.Kind), m.Provider, m.CadenceMin, m.LifeHours, m.WarmupMin, m.TauMin}
}

type devicesProfileResponse struct {
	PumpPreset        string               `json:"pump_preset"`
	Pump              delivery.PumpProfile `json:"pump"`
	Formulation       string               `json:"formulation"`
	FormulationParams delivery.Formulation `json:"formulation_params"`
	SensorPresetID    string               `json:"sensor_preset_id"`
	Sensor            sensorJSON           `json:"sensor"`
	EffectiveFrom     string               `json:"effective_from,omitempty"`
	Notes             string               `json:"notes,omitempty"`
}

func devicesToResponse(d ActiveDevices) devicesProfileResponse {
	r := devicesProfileResponse{
		PumpPreset: d.Pump.Name, Pump: d.Pump,
		Formulation: d.Formulation.Name, FormulationParams: d.Formulation,
		SensorPresetID: d.SensorPresetID, Sensor: sensorToJSON(d.Sensor), Notes: d.Notes,
	}
	if !d.EffectiveFrom.IsZero() && d.EffectiveFrom.Unix() > 0 {
		r.EffectiveFrom = d.EffectiveFrom.UTC().Format(time.RFC3339)
	}
	return r
}

// handleDevicesProfile serves GET/PUT /api/devices/profile.
func handleDevicesProfile(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		d := ActiveDevicesAt(time.Now())
		writeJSON(w, http.StatusOK, devicesToResponse(d))
	case http.MethodPut:
		var req DeviceTransitionRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		d, err := appendDeviceTransition(getDB(), req, time.Now())
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, devicesToResponse(d))
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

type deviceHistoryItem struct {
	ID             int64  `json:"id"`
	EffectiveFrom  string `json:"effective_from"`
	PumpPreset     string `json:"pump_preset"`
	Modality       string `json:"modality"`
	Formulation    string `json:"formulation"`
	SensorPresetID string `json:"sensor_preset_id"`
	Notes          string `json:"notes,omitempty"`
	IsSeed         bool   `json:"is_seed"`
	Active         bool   `json:"active"`
}

// handleDevicesHistory serves GET /api/devices/history (chronological).
func handleDevicesHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tl := getDeviceTimeline()
	items := []deviceHistoryItem{}
	if tl.Len() == 0 {
		cur := currentActiveDevices()
		items = append(items, deviceHistoryItem{
			PumpPreset: cur.Pump.Name, Modality: string(cur.Pump.Modality),
			Formulation: cur.Formulation.Name, SensorPresetID: cur.SensorPresetID,
			Notes: "Initial configuration", IsSeed: true, Active: true,
		})
	} else {
		now := time.Now()
		activeAt := tl.At(now).EffectiveFrom
		for _, e := range tl.entries {
			items = append(items, deviceHistoryItem{
				ID: e.ID, EffectiveFrom: e.EffectiveFrom.UTC().Format(time.RFC3339),
				PumpPreset: e.Pump.Name, Modality: string(e.Pump.Modality),
				Formulation: e.Formulation.Name, SensorPresetID: e.SensorPresetID,
				Notes: e.Notes, IsSeed: e.IsSeed, Active: e.EffectiveFrom.Equal(activeAt),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"history": items})
}
