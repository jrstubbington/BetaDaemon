package main

import (
	"sync"
	"betadaemon/pkg/glucose"
)

// isBGM reports whether a stored bg_readings.source value classifies as a
// capillary blood glucose measurement ("fingerstick" or "fingerstick_hi")
// via glucose.NormalizeSource (provider/pump plan step 1.13).
func isBGM(source string) bool {
	kind, _ := glucose.NormalizeSource(source)
	return kind == glucose.KindBGM
}

// isCGM reports whether a stored bg_readings.source value classifies as a
// continuous interstitial glucose reading ("cgm", empty DB default, or
// unknown legacy value) via glucose.NormalizeSource (plan step 1.13).
func isCGM(source string) bool {
	kind, _ := glucose.NormalizeSource(source)
	return kind == glucose.KindCGM
}

// isCensoredHigh reports whether a stored bg_readings.source value represents
// a meter upper-limit HI reading ("fingerstick_hi") via glucose.NormalizeSource.
func isCensoredHigh(source string) bool {
	_, censor := glucose.NormalizeSource(source)
	return censor == glucose.CensorHigh
}

// defaultSensorMeta returns the default glucose.SensorMetadata matching a
// reading's normalized source kind (DefaultBGM for BGM/fingerstick, DefaultCGM
// for CGM), reproducing the legacy EnKF observation noise curves exactly.
func defaultSensorMeta(source string) *glucose.SensorMetadata {
	if isBGM(source) {
		m := glucose.DefaultBGM()
		return &m
	}
	m := getActiveCGMMetadata()
	return &m
}

var (
	activeCGMMetaMu sync.RWMutex
	activeCGMMeta   = glucose.DefaultCGM()
)

// getActiveCGMMetadata returns the active CGM sensor metadata (default:
// glucose.DefaultCGM(), i.e. 5-min Dexcom cadence — bit-identical legacy
// gating). Provider wiring (plan step 3.3/3.5) may swap it with
// setActiveCGMMetadata, e.g. a 15-min LibreLinkUp feed.
func getActiveCGMMetadata() glucose.SensorMetadata {
	activeCGMMetaMu.RLock()
	defer activeCGMMetaMu.RUnlock()
	return activeCGMMeta
}

func setActiveCGMMetadata(m glucose.SensorMetadata) {
	activeCGMMetaMu.Lock()
	activeCGMMeta = m
	activeCGMMetaMu.Unlock()
}

// cgmFreshnessMin is the CGM freshness window: 20 min at the default 5-min
// cadence, scaled up for slower feeds (plan step 3.5).
func cgmFreshnessMin() float64 {
	m := getActiveCGMMetadata()
	return 20.0 * glucose.CadenceScaleOf(&m)
}

// sensorMetaFor returns the observation metadata for a reading of the given
// source using the sensor that was active in d (see ActiveDevicesAt), so
// historical replays use the CGM actually worn then. BGM/fingerstick readings
// always use glucose.DefaultBGM().
func sensorMetaFor(source string, d ActiveDevices) *glucose.SensorMetadata {
	if isBGM(source) {
		m := glucose.DefaultBGM()
		return &m
	}
	m := d.CGMMeta()
	return &m
}
