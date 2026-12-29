package main

import (
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"betadaemon/pkg/dbschema"
)

// SubjectDemographics stores optional subject-level anthropometrics parsed from
// a metadata/demographics CSV or JSON file alongside the AZT1D time-series.
type SubjectDemographics struct {
	SubjectID  string  `json:"subject_id"`
	WeightKg   float64 `json:"weight_kg,omitempty"`
	HeightCm   float64 `json:"height_cm,omitempty"`
	Sex        string  `json:"sex,omitempty"`
	BodyFatPct float64 `json:"body_fat_pct,omitempty"`
}

// SubjectSource describes a discovered subject time-series source. When
// FilterCol >= 0, rows are filtered from a combined multi-subject CSV.
type SubjectSource struct {
	SubjectID   string
	FilePath    string
	FilterCol   int
	FilterValue string
}

// IngestStats records row counts imported into a subject's isolated SQLite DB.
type IngestStats struct {
	RowsRead     int
	BGReadings   int
	Meals        int
	AIEstMeals   int
	Boluses      int
	BasalChanges int
	StartTime    time.Time
	EndTime      time.Time
}

func normHeader(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func findCol(headerMap map[string]int, aliases ...string) int {
	for _, a := range aliases {
		if idx, ok := headerMap[normHeader(a)]; ok {
			return idx
		}
	}
	return -1
}

func buildHeaderMap(header []string) map[string]int {
	m := make(map[string]int, len(header))
	for i, h := range header {
		key := normHeader(h)
		if key != "" {
			if _, exists := m[key]; !exists {
				m[key] = i
			}
		}
	}
	return m
}

func cell(rec []string, idx int) string {
	if idx < 0 || idx >= len(rec) {
		return ""
	}
	return strings.TrimSpace(rec[idx])
}

func parseFloatLoose(s string) (float64, bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
	if s == "" {
		return 0, false
	}
	switch strings.ToLower(s) {
	case "na", "nan", "null", "none", "-":
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func parseCGMLoose(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	switch strings.ToLower(s) {
	case "low":
		return 40.0, true
	case "high":
		return 400.0, true
	}
	v, ok := parseFloatLoose(s)
	if !ok || v < 20.0 || v > 600.0 {
		return 0, false
	}
	return v, true
}

var timeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05Z07:00",
	"2006-01-02 15:04:05-07:00",
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"01/02/2006 15:04:05",
	"01/02/2006 15:04",
	"1/2/2006 15:04:05",
	"1/2/2006 15:04",
	"01/02/2006 3:04:05 PM",
	"01/02/2006 3:04 PM",
	"1/2/2006 3:04:05 PM",
	"1/2/2006 3:04 PM",
	"2006-01-02",
}

func parseFlexibleTime(s string) (time.Time, error) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "\uFEFF"))
	if s == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	for _, layout := range timeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse time %q", s)
}

var numSuffixRE = regexp.MustCompile(`(\d+)`)

func canonicalSubjectKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimSuffix(s, ".csv")
	if m := numSuffixRE.FindString(s); m != "" {
		if n, err := strconv.Atoi(m); err == nil {
			return fmt.Sprintf("num:%d", n)
		}
	}
	return "str:" + normHeader(s)
}

func subjectSortLess(a, b string) bool {
	ma := numSuffixRE.FindString(a)
	mb := numSuffixRE.FindString(b)
	if ma != "" && mb != "" {
		na, ea := strconv.Atoi(ma)
		nb, eb := strconv.Atoi(mb)
		if ea == nil && eb == nil && na != nb {
			return na < nb
		}
	}
	return strings.ToLower(a) < strings.ToLower(b)
}

func isMetadataFilename(name string) bool {
	low := strings.ToLower(name)
	for _, tok := range []string{"demographic", "metadata", "readme", "subject_info", "subjects.", "patients.", "patient_info", "summary"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// LoadDemographics scans dataDir for optional demographics/metadata CSV or JSON
// files and indexes them by canonical subject key.
func LoadDemographics(dataDir string) (map[string]SubjectDemographics, error) {
	out := make(map[string]SubjectDemographics)
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return out, fmt.Errorf("read data dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		low := strings.ToLower(name)
		if !isMetadataFilename(low) {
			continue
		}
		path := filepath.Join(dataDir, name)
		switch {
		case strings.HasSuffix(low, ".json"):
			if err := loadDemographicsJSON(path, out); err != nil {
				return out, err
			}
		case strings.HasSuffix(low, ".csv"):
			if err := loadDemographicsCSV(path, out); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

func loadDemographicsJSON(path string, out map[string]SubjectDemographics) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var list []SubjectDemographics
	if err := json.Unmarshal(raw, &list); err == nil {
		for _, d := range list {
			if strings.TrimSpace(d.SubjectID) != "" {
				out[canonicalSubjectKey(d.SubjectID)] = d
			}
		}
		return nil
	}
	var byID map[string]SubjectDemographics
	if err := json.Unmarshal(raw, &byID); err == nil {
		for k, d := range byID {
			if d.SubjectID == "" {
				d.SubjectID = k
			}
			out[canonicalSubjectKey(d.SubjectID)] = d
		}
		return nil
	}
	return nil
}

func loadDemographicsCSV(path string, out map[string]SubjectDemographics) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil
	}
	hm := buildHeaderMap(header)
	idCol := findCol(hm, "subject", "subject_id", "subjectid", "patient", "patient_id", "id")
	if idCol < 0 {
		return nil
	}
	wKgCol := findCol(hm, "weight_kg", "weightkg", "weight", "body_weight_kg", "bw_kg")
	wLbCol := findCol(hm, "weight_lb", "weightlb", "weight_lbs", "lbs")
	hCmCol := findCol(hm, "height_cm", "heightcm", "height")
	hInCol := findCol(hm, "height_in", "heightin")
	hMCol := findCol(hm, "height_m", "heightm")
	sexCol := findCol(hm, "sex", "gender")
	bfCol := findCol(hm, "body_fat_pct", "bodyfatpct", "body_fat", "bodyfat", "bf_pct")

	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		sid := cell(rec, idCol)
		if sid == "" {
			continue
		}
		d := SubjectDemographics{SubjectID: sid}
		if v, ok := parseFloatLoose(cell(rec, wKgCol)); ok && v >= 30 && v <= 250 {
			d.WeightKg = v
		} else if v, ok := parseFloatLoose(cell(rec, wLbCol)); ok {
			kg := v * 0.45359237
			if kg >= 30 && kg <= 250 {
				d.WeightKg = kg
			}
		}
		if v, ok := parseFloatLoose(cell(rec, hCmCol)); ok {
			if v > 1.0 && v < 2.5 {
				v *= 100.0 // meters entered in height column
			}
			if v >= 100 && v <= 240 {
				d.HeightCm = v
			}
		} else if v, ok := parseFloatLoose(cell(rec, hInCol)); ok {
			cm := v * 2.54
			if cm >= 100 && cm <= 240 {
				d.HeightCm = cm
			}
		} else if v, ok := parseFloatLoose(cell(rec, hMCol)); ok {
			cm := v * 100.0
			if cm >= 100 && cm <= 240 {
				d.HeightCm = cm
			}
		}
		if s, ok := normalizeSex(cell(rec, sexCol)); ok {
			d.Sex = s
		}
		if v, ok := parseFloatLoose(cell(rec, bfCol)); ok && v >= 3 && v <= 65 {
			d.BodyFatPct = v
		}
		out[canonicalSubjectKey(sid)] = d
	}
	return nil
}

// DiscoverSubjects finds per-subject AZT1D CSV files (up to depth 3) or a
// single combined multi-subject CSV containing a subject identifier column.
func DiscoverSubjects(dataDir string) ([]SubjectSource, error) {
	info, err := os.Stat(dataDir)
	if err != nil {
		return nil, fmt.Errorf("stat data-dir %s: %w", dataDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("data-dir %s is not a directory", dataDir)
	}

	baseDepth := strings.Count(filepath.Clean(dataDir), string(os.PathSeparator))
	var csvFiles []string
	err = filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		depth := strings.Count(filepath.Clean(path), string(os.PathSeparator)) - baseDepth
		if d.IsDir() {
			if depth > 3 {
				return fs.SkipDir
			}
			return nil
		}
		low := strings.ToLower(d.Name())
		if !strings.HasSuffix(low, ".csv") || isMetadataFilename(low) {
			return nil
		}
		csvFiles = append(csvFiles, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(csvFiles) == 0 {
		return nil, fmt.Errorf("no CSV files found in %s", dataDir)
	}
	sort.Strings(csvFiles)

	// Detect combined multi-subject CSV when only one CSV exists.
	if len(csvFiles) == 1 {
		if multi, ok := tryDiscoverMultiSubjectCSV(csvFiles[0]); ok && len(multi) > 1 {
			return multi, nil
		}
	}

	sources := make([]SubjectSource, 0, len(csvFiles))
	for _, p := range csvFiles {
		base := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		sid := base
		if isGenericTimeSeriesName(base) {
			parent := filepath.Base(filepath.Dir(p))
			if parent != "" && parent != "." && filepath.Clean(filepath.Dir(p)) != filepath.Clean(dataDir) {
				sid = parent
			}
		}
		sources = append(sources, SubjectSource{
			SubjectID: sid,
			FilePath:  p,
			FilterCol: -1,
		})
	}
	sort.Slice(sources, func(i, j int) bool {
		return subjectSortLess(sources[i].SubjectID, sources[j].SubjectID)
	})
	return sources, nil
}

func isGenericTimeSeriesName(base string) bool {
	switch normHeader(base) {
	case "data", "cgm", "timeseries", "processed", "events", "log", "azt1d":
		return true
	}
	return false
}

func tryDiscoverMultiSubjectCSV(path string) ([]SubjectSource, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, false
	}
	hm := buildHeaderMap(header)
	subjCol := findCol(hm, "subject", "subject_id", "subjectid", "patient", "patient_id", "participant", "participant_id")
	if subjCol < 0 {
		return nil, false
	}
	seen := make(map[string]bool)
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		val := cell(rec, subjCol)
		if val != "" {
			seen[val] = true
		}
	}
	if len(seen) <= 1 {
		return nil, false
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return subjectSortLess(ids[i], ids[j]) })
	out := make([]SubjectSource, 0, len(ids))
	for _, id := range ids {
		out = append(out, SubjectSource{
			SubjectID:   id,
			FilePath:    path,
			FilterCol:   subjCol,
			FilterValue: id,
		})
	}
	return out, true
}

// IngestSubjectToDB imports a single AZT1D subject CSV (and optional
// demographics) into an isolated BetaDaemon SQLite database inside one
// transaction.
func IngestSubjectToDB(db *sql.DB, src SubjectSource, demo *SubjectDemographics) (IngestStats, error) {
	var stats IngestStats
	f, err := os.Open(src.FilePath)
	if err != nil {
		return stats, fmt.Errorf("open %s: %w", src.FilePath, err)
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return stats, fmt.Errorf("read header %s: %w", src.FilePath, err)
	}
	hm := buildHeaderMap(header)

	tsCol := findCol(hm, "eventdatetime", "timestamp", "datetime", "time", "date_time", "displaytime", "ts")
	if tsCol < 0 {
		return stats, fmt.Errorf("%s: missing timestamp column (header=%v)", src.FilePath, header)
	}
	cgmCol := findCol(hm, "cgm", "readings (cgm / bgm)", "readingscgmbgm", "cgmbgm", "readings", "bg", "glucose", "glucosevalue", "sgv", "bg_mgdl", "bloodglucose", "valuemgdl")
	carbCol := findCol(hm, "carbsize", "carbs", "carb", "carbohydrates", "carbinput", "carbs_g", "mealcarbs")
	sugarCol := findCol(hm, "sugars", "sugar", "sugar_g", "sugars_g")
	fatCol := findCol(hm, "fat", "fat_g", "fats")
	protCol := findCol(hm, "protein", "protein_g")
	fiberCol := findCol(hm, "fiber", "fiber_g")
	giCol := findCol(hm, "glycemicindex", "gi", "glycemic_index")
	confCol := findCol(hm, "sourceconfidence", "source_confidence", "mealconfidence", "meal_confidence")
	bolusCol := findCol(hm, "totalbolusinsulindelivered", "bolus", "bolusvolumedelivered", "bolusinsulin", "bolus_u", "totalbolus")
	foodBolusCol := findCol(hm, "fooddelivered", "carbbolus", "mealbolus")
	corrBolusCol := findCol(hm, "correctiondelivered", "correctionbolus")
	durCol := findCol(hm, "bolusduration", "extendeddurationmin", "durationmin", "duration")
	basalCol := findCol(hm, "basal", "basalrate", "basalinsulin", "basal_u_hr", "scheduledbasalrate", "rateuhr")
	stepsCol := findCol(hm, "steps", "steprate")
	hrCol := findCol(hm, "heartrate", "heartratebpm", "hr")
	modeCol := findCol(hm, "devicemode", "mode")

	type rawEvent struct {
		ts         time.Time
		hasCGM     bool
		cgm        float64
		carbs      float64
		sugars     float64
		fat        float64
		protein    float64
		fiber      float64
		gi         int
		conf       string
		bolus      float64
		durMin     int
		hasBasal   bool
		basalRate  float64
		hasAct     bool
		steps      int
		hasHR      bool
		hr         float64
		deviceMode string
	}

	var events []rawEvent
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		if src.FilterCol >= 0 && cell(rec, src.FilterCol) != src.FilterValue {
			continue
		}
		ts, err := parseFlexibleTime(cell(rec, tsCol))
		if err != nil {
			continue
		}
		stats.RowsRead++
		ev := rawEvent{ts: ts, deviceMode: strings.ToLower(cell(rec, modeCol))}
		if v, ok := parseCGMLoose(cell(rec, cgmCol)); ok {
			ev.hasCGM = true
			ev.cgm = v
		}
		if v, ok := parseFloatLoose(cell(rec, carbCol)); ok && v > 0 {
			ev.carbs = v
			ev.conf = dbschema.NormalizeMealSourceConfidence(cell(rec, confCol))
		}
		if v, ok := parseFloatLoose(cell(rec, sugarCol)); ok && v > 0 {
			ev.sugars = v
		}
		if v, ok := parseFloatLoose(cell(rec, fatCol)); ok && v > 0 {
			ev.fat = v
		}
		if v, ok := parseFloatLoose(cell(rec, protCol)); ok && v > 0 {
			ev.protein = v
		}
		if v, ok := parseFloatLoose(cell(rec, fiberCol)); ok && v > 0 {
			ev.fiber = v
		}
		if v, ok := parseFloatLoose(cell(rec, giCol)); ok && v > 0 {
			ev.gi = int(math.Round(v))
		}
		if v, ok := parseFloatLoose(cell(rec, bolusCol)); ok && v > 0 {
			ev.bolus = v
		} else {
			fb, _ := parseFloatLoose(cell(rec, foodBolusCol))
			cb, _ := parseFloatLoose(cell(rec, corrBolusCol))
			if fb+cb > 0 {
				ev.bolus = fb + cb
			}
		}
		if v, ok := parseFloatLoose(cell(rec, durCol)); ok && v > 0 {
			ev.durMin = int(math.Round(v))
		}
		if v, ok := parseFloatLoose(cell(rec, basalCol)); ok && v >= 0 && v <= 15.0 {
			ev.hasBasal = true
			ev.basalRate = v
		}
		if v, ok := parseFloatLoose(cell(rec, stepsCol)); ok && v > 0 {
			ev.hasAct = true
			ev.steps = int(math.Round(v))
		}
		if v, ok := parseFloatLoose(cell(rec, hrCol)); ok && v >= 30 && v <= 240 {
			ev.hasAct = true
			ev.hasHR = true
			ev.hr = v
		}
		events = append(events, ev)
	}
	if len(events) == 0 {
		return stats, fmt.Errorf("%s (%s): zero valid timestamped rows", src.FilePath, src.SubjectID)
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].ts.Before(events[j].ts) })
	stats.StartTime = events[0].ts
	stats.EndTime = events[len(events)-1].ts

	tx, err := db.Begin()
	if err != nil {
		return stats, err
	}
	defer func() { _ = tx.Rollback() }()

	bgStmt, err := tx.Prepare(`INSERT INTO bg_readings (timestamp, value_mgdl, trend, source) VALUES (?, ?, '', 'cgm')`)
	if err != nil {
		return stats, err
	}
	defer bgStmt.Close()

	mealStmt, err := tx.Prepare(`INSERT INTO meals (timestamp, carbs_g, fat_g, protein_g, sugar_g, name, fiber_g, glycemic_index, source_confidence) VALUES (?, ?, ?, ?, ?, 'AZT1D Meal', ?, ?, ?)`)
	if err != nil {
		return stats, err
	}
	defer mealStmt.Close()

	bolusStmt, err := tx.Prepare(`INSERT INTO insulin_doses (timestamp, units, type, duration_min) VALUES (?, ?, 'rapid', ?)`)
	if err != nil {
		return stats, err
	}
	defer bolusStmt.Close()

	basalStmt, err := tx.Prepare(`INSERT INTO basal_rates (timestamp, rate_u_hr) VALUES (?, ?)`)
	if err != nil {
		return stats, err
	}
	defer basalStmt.Close()

	actStmt, err := tx.Prepare(`INSERT INTO activity_data (timestamp, steps, heart_rate_bpm) VALUES (?, ?, ?)`)
	if err != nil {
		return stats, err
	}
	defer actStmt.Close()

	lastBasalValid := false
	lastBasalRate := -1.0
	for _, ev := range events {
		tsStr := ev.ts.Format(time.RFC3339)
		if ev.hasCGM {
			if _, err := bgStmt.Exec(tsStr, ev.cgm); err != nil {
				return stats, err
			}
			stats.BGReadings++
		}
		if ev.carbs > 0 {
			if _, err := mealStmt.Exec(tsStr, ev.carbs, ev.fat, ev.protein, ev.sugars, ev.fiber, ev.gi, ev.conf); err != nil {
				return stats, err
			}
			stats.Meals++
			if ev.conf == dbschema.MealSourceAIEstimate {
				stats.AIEstMeals++
			}
		}
		if ev.bolus > 0 {
			if _, err := bolusStmt.Exec(tsStr, ev.bolus, ev.durMin); err != nil {
				return stats, err
			}
			stats.Boluses++
		}
		if ev.hasBasal && (!lastBasalValid || math.Abs(ev.basalRate-lastBasalRate) > 1e-4) {
			if _, err := basalStmt.Exec(tsStr, ev.basalRate); err != nil {
				return stats, err
			}
			lastBasalValid = true
			lastBasalRate = ev.basalRate
			stats.BasalChanges++
		}
		if ev.hasAct {
			var hrVal interface{}
			if ev.hasHR {
				hrVal = ev.hr
			}
			if _, err := actStmt.Exec(tsStr, ev.steps, hrVal); err != nil {
				return stats, err
			}
		}
	}

	weightKg := defaultWeightKg
	if demo != nil && demo.WeightKg >= 30.0 && demo.WeightKg <= 250.0 {
		weightKg = demo.WeightKg
		var bfVal interface{}
		if demo.BodyFatPct >= 3.0 && demo.BodyFatPct <= 65.0 {
			bfVal = demo.BodyFatPct
		}
		refTS := stats.StartTime.Format(time.RFC3339)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO weight_measurements (timestamp, weight_kg, body_fat_pct, source, created_at_utc) VALUES (?, ?, ?, 'azt1d_demographics', ?)`,
			refTS, weightKg, bfVal, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return stats, err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('body_weight_kg', ?)`, weightKg); err != nil {
		return stats, err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO user_settings (key, value) VALUES ('target_bg', ?)`, defaultTargetBG); err != nil {
		return stats, err
	}
	if demo != nil && (demo.HeightCm >= 100.0 || demo.Sex != "" || demo.BodyFatPct >= 3.0) {
		var hVal, bfVal, sexVal interface{}
		if demo.HeightCm >= 100.0 && demo.HeightCm <= 240.0 {
			hVal = demo.HeightCm
		}
		if demo.BodyFatPct >= 3.0 && demo.BodyFatPct <= 65.0 {
			bfVal = demo.BodyFatPct
		}
		if s, ok := normalizeSex(demo.Sex); ok && s != "" {
			sexVal = s
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO patient_anthropometrics (id, height_cm, sex, default_body_fat_pct, updated_at_utc) VALUES (1, ?, ?, ?, ?)`,
			hVal, sexVal, bfVal, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return stats, err
		}
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}
