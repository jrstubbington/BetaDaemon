package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestGlookoReadOnlyDiagnostics is deliberately opt-in: normal tests never use
// credentials or the network. It never opens a database or calls FetchInsulinData.
func TestGlookoReadOnlyDiagnostics(t *testing.T) {
	if os.Getenv("GLOOKO_INSPECT_READONLY") != "1" {
		t.Skip("set GLOOKO_INSPECT_READONLY=1 for a read-only live API probe")
	}
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	date := os.Getenv("GLOOKO_INSPECT_DATE")
	if date == "" {
		date = time.Now().In(loc).Format("2006-01-02")
	}
	start, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		t.Fatal(err)
	}
	c := NewGlookoClient()
	if err := c.Authenticate(); err != nil {
		t.Fatal(err)
	}
	q := url.Values{
		"patient":          {c.PatientID},
		"startDate":        {start.UTC().Format(time.RFC3339)},
		"endDate":          {start.AddDate(0, 0, 1).UTC().Format(time.RFC3339)},
		"locale":           {"en-GB"},
		"insulinTooltips":  {"true"},
		"filterBgReadings": {"true"},
		"splitByDay":       {"false"},
	}
	query := q.Encode() + "&series[]=deliveredBolus&series[]=scheduledBasal"
	req, err := http.NewRequest(http.MethodGet, c.APIBase+"/api/v3/graph/data?"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", c.DashboardOrigin)
	req.Header.Set("Referer", c.DashboardOrigin+"/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0")
	req.URL.Opaque = req.URL.Path + "?" + query
	resp, err := c.Client.Do(req)
	if err != nil {
		// Do not include the request URL (which contains a patient identifier).
		t.Fatal("graph request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("graph status: %d", resp.StatusCode)
	}
	var data map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		t.Fatal(err)
	}
	keys := func(m map[string]interface{}) []string {
		result := make([]string, 0, len(m))
		for key := range m {
			result = append(result, key)
		}
		sort.Strings(result)
		return result
	}
	t.Logf("response keys: %v", keys(data))
	var inspect func(string, interface{})
	inspect = func(path string, value interface{}) {
		switch v := value.(type) {
		case map[string]interface{}:
			for _, key := range keys(v) {
				inspect(path+"."+key, v[key])
			}
		case []interface{}:
			for i, item := range v {
				inspect(fmt.Sprintf("%s[%d]", path, i), item)
			}
		default:
			key := strings.ToLower(path[strings.LastIndex(path, ".")+1:])
			if strings.Contains(key, "time") || strings.Contains(key, "offset") || strings.Contains(key, "zone") || strings.Contains(key, "date") || key == "insulindelivered" {
				t.Logf("raw %s=%v", path, v)
				if key == "timestamp" {
					if s, ok := v.(string); ok {
						current := c.parseGlookoTimestamp(s)
						t.Logf("parsed %s: UTC=%s Chicago=%s", path, current.Format(time.RFC3339Nano), current.In(loc).Format(time.RFC3339Nano))
					}
				}
			}
		}
	}
	for _, key := range keys(data) {
		if key != "series" {
			inspect(key, data[key])
		}
	}
	series, ok := data["series"].(map[string]interface{})
	if !ok {
		t.Fatal("missing series map")
	}
	for _, name := range []string{"deliveredBolus", "scheduledBasal"} {
		entries, _ := series[name].([]interface{})
		t.Logf("%s count=%d", name, len(entries))
		for i, entry := range entries {
			// All boluses, but only a few basal samples to keep diagnostics bounded.
			if name == "scheduledBasal" && i >= 3 {
				break
			}
			if m, ok := entry.(map[string]interface{}); ok {
				t.Logf("%s[%d] keys=%v", name, i, keys(m))
			}
			inspect(fmt.Sprintf("%s[%d]", name, i), entry)
		}
	}
}
