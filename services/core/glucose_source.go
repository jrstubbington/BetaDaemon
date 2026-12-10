package main

import (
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
	m := glucose.DefaultCGM()
	return &m
}
