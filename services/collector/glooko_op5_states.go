package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"time"
)

// OP5BasalInterval is one parsed Omnipod 5 Automated Mode state interval in UTC.
type OP5BasalInterval struct {
	StartUTC time.Time
	EndUTC   time.Time
	State    string
}

func naiveEpochToUTC(xSec int64, loc *time.Location) time.Time {
	naive := time.Unix(xSec, 0).UTC()
	if loc == nil {
		return naive
	}
	local := time.Date(naive.Year(), naive.Month(), naive.Day(), naive.Hour(), naive.Minute(), naive.Second(), 0, loc)
	return local.UTC()
}

// parseGlookoBasalBarIntervals parses Glooko Highcharts step-bar series
// (basalBarAutomated, basalBarAutomatedMax, basalBarAutomatedSuspend) where `x`
// encodes pump-local wall-clock seconds as epoch UTC and `y` toggles 0 -> 1 -> 0 (or null).
func parseGlookoBasalBarIntervals(points []interface{}, state string, loc *time.Location) []OP5BasalInterval {
	if len(points) == 0 {
		return nil
	}
	type pt struct {
		x int64
		y float64
		n bool // null
	}
	parsed := make([]pt, 0, len(points))
	for _, raw := range points {
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		xVal, ok := m["x"].(float64)
		if !ok {
			continue
		}
		yRaw, exists := m["y"]
		if !exists || yRaw == nil {
			parsed = append(parsed, pt{x: int64(xVal), n: true})
			continue
		}
		yVal, ok := yRaw.(float64)
		if !ok {
			parsed = append(parsed, pt{x: int64(xVal), n: true})
			continue
		}
		parsed = append(parsed, pt{x: int64(xVal), y: yVal})
	}

	var out []OP5BasalInterval
	seen := make(map[string]struct{})
	active := false
	var startX int64

	emit := func(endX int64) {
		if !active {
			return
		}
		active = false
		if endX <= startX {
			return
		}
		sUTC := naiveEpochToUTC(startX, loc)
		eUTC := naiveEpochToUTC(endX, loc)
		if !eUTC.After(sUTC) {
			return
		}
		key := fmt.Sprintf("%d|%d|%s", sUTC.Unix(), eUTC.Unix(), state)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, OP5BasalInterval{
			StartUTC: sUTC,
			EndUTC:   eUTC,
			State:    state,
		})
	}

	for _, p := range parsed {
		if p.n {
			emit(p.x)
			continue
		}
		if p.y >= 0.5 {
			if !active {
				active = true
				startX = p.x
			}
		} else {
			emit(p.x)
		}
	}
	if active && len(parsed) > 0 {
		emit(parsed[len(parsed)-1].x)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartUTC.Equal(out[j].StartUTC) {
			return out[i].StartUTC.Before(out[j].StartUTC)
		}
		return out[i].EndUTC.Before(out[j].EndUTC)
	})
	return out
}

func (c *GlookoClient) glookoGET(rawURL string) ([]byte, error) {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if c.DashboardOrigin != "" {
		req.Header.Set("Origin", c.DashboardOrigin)
		req.Header.Set("Referer", c.DashboardOrigin+"/")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")
	resp, err := c.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("glooko GET failed (%d): %s", resp.StatusCode, string(body))
	}
	return body, nil
}

// FetchOP5AutoBasalData fetches Omnipod 5 Automated Mode state intervals
// (basalBarAutomated, basalBarAutomatedMax, basalBarAutomatedSuspend) and daily
// insulin totals from /api/v3/graph/statistics/overall over [startUTC, endUTC].
// Keeps FetchInsulinData's 5-series contract completely untouched.
func (c *GlookoClient) FetchOP5AutoBasalData(db *sql.DB, startUTC, endUTC time.Time) error {
	if c.PatientID == "" {
		return fmt.Errorf("not authenticated with Glooko")
	}
	if db == nil {
		return fmt.Errorf("database unavailable")
	}
	startUTC = startUTC.UTC()
	endUTC = endUTC.UTC()
	if !endUTC.After(startUTC) {
		return nil
	}

	loc := glookoPumpLocation
	if loc == nil {
		loc = time.UTC
	}

	// 1. Fetch OP5 basal state bar series.
	q := url.Values{}
	q.Set("patient", c.PatientID)
	q.Set("startDate", startUTC.Format("2006-01-02T15:04:05.000Z"))
	q.Set("endDate", endUTC.Format("2006-01-02T15:04:05.000Z"))
	q.Set("locale", "en-GB")
	q.Set("splitByDay", "false")
	seriesMapSpec := []struct {
		series string
		state  string
	}{
		{"basalBarAutomated", "automated"},
		{"basalBarAutomatedMax", "automated_max"},
		{"basalBarAutomatedSuspend", "automated_suspend"},
	}
	for _, s := range seriesMapSpec {
		q.Add("series[]", s.series)
	}

	graphBody, err := c.glookoGET(c.APIBase + "/api/v3/graph/data?" + q.Encode())
	if err != nil {
		return err
	}
	var graphResp struct {
		Series map[string][]interface{} `json:"series"`
	}
	if err := json.Unmarshal(graphBody, &graphResp); err != nil {
		return fmt.Errorf("decode OP5 basal bar graph data: %w", err)
	}

	insertedStates := 0
	for _, spec := range seriesMapSpec {
		intervals := parseGlookoBasalBarIntervals(graphResp.Series[spec.series], spec.state, loc)
		for _, iv := range intervals {
			res, execErr := db.Exec(
				`INSERT OR IGNORE INTO op5_basal_states (start_ts, end_ts, state, source) VALUES (?, ?, ?, 'glooko')`,
				iv.StartUTC.Format("2006-01-02 15:04:05"),
				iv.EndUTC.Format("2006-01-02 15:04:05"),
				iv.State,
			)
			if execErr == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					insertedStates++
				}
			}
		}
	}

	// 2. Fetch daily insulin totals & OP5 mode percentages (capped to last 14 days).
	firstDay := time.Date(startUTC.Year(), startUTC.Month(), startUTC.Day(), 0, 0, 0, 0, time.UTC)
	lastDay := time.Date(endUTC.Year(), endUTC.Month(), endUTC.Day(), 0, 0, 0, 0, time.UTC)
	minDay := lastDay.AddDate(0, 0, -13)
	if firstDay.Before(minDay) {
		firstDay = minDay
	}

	upsertedDays := 0
	for day := firstDay; !day.After(lastDay); day = day.AddDate(0, 0, 1) {
		dayEnd := day.Add(24 * time.Hour)
		if dayEnd.After(endUTC) {
			dayEnd = endUTC
		}
		if !dayEnd.After(day) {
			continue
		}
		sq := url.Values{}
		sq.Set("patient", c.PatientID)
		sq.Set("startDate", day.Format("2006-01-02T15:04:05.000Z"))
		sq.Set("endDate", dayEnd.Format("2006-01-02T15:04:05.000Z"))
		sq.Set("egv", "true")
		sq.Set("includeInsulin", "true")
		sq.Set("includeDeviceStats", "true")
		sq.Set("includePumpModes", "true")

		statBody, statErr := c.glookoGET(c.APIBase + "/api/v3/graph/statistics/overall?" + sq.Encode())
		if statErr != nil {
			log.Printf("[GlookoOP5] daily stats %s skipped: %v", day.Format("2006-01-02"), statErr)
			continue
		}
		var stats struct {
			BasalUnitsPerDay               float64 `json:"basalUnitsPerDay"`
			BolusUnitsPerDay               float64 `json:"bolusUnitsPerDay"`
			TotalPumpInsulinPerDay         float64 `json:"totalPumpInsulinPerDay"`
			OP5PumpModeAutomaticPercentage float64 `json:"op5PumpModeAutomaticPercentage"`
			OP5PumpModeManualPercentage    float64 `json:"op5PumpModeManualPercentage"`
		}
		if unmarshalErr := json.Unmarshal(statBody, &stats); unmarshalErr != nil {
			continue
		}
		if stats.TotalPumpInsulinPerDay <= 0 && stats.BasalUnitsPerDay <= 0 {
			continue
		}
		_, execErr := db.Exec(`
			INSERT INTO glooko_daily_insulin (day_date, basal_units, bolus_units, total_units, auto_mode_pct, manual_mode_pct, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(day_date) DO UPDATE SET
				basal_units = excluded.basal_units,
				bolus_units = excluded.bolus_units,
				total_units = excluded.total_units,
				auto_mode_pct = excluded.auto_mode_pct,
				manual_mode_pct = excluded.manual_mode_pct,
				updated_at = CURRENT_TIMESTAMP`,
			day.Format("2006-01-02"),
			stats.BasalUnitsPerDay,
			stats.BolusUnitsPerDay,
			stats.TotalPumpInsulinPerDay,
			stats.OP5PumpModeAutomaticPercentage,
			stats.OP5PumpModeManualPercentage,
		)
		if execErr == nil {
			upsertedDays++
		}
	}

	if insertedStates > 0 || upsertedDays > 0 {
		log.Printf("[GlookoOP5] Synced: %d new basal state intervals, %d daily insulin rows", insertedStates, upsertedDays)
	}
	return nil
}
