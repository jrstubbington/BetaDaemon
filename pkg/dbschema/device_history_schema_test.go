package dbschema

import (
	"testing"
	"time"
)

func TestDeviceHistorySchemaIdempotentAndOrdered(t *testing.T) {
	db := openTestDB(t)
	for i := 0; i < 2; i++ {
		if err := ApplyDeviceHistorySchema(db); err != nil {
			t.Fatalf("apply #%d: %v", i, err)
		}
	}
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	// Insert out of order; list must be chronological.
	for _, r := range []DeviceHistoryRow{
		{EffectiveFrom: base.Add(48 * time.Hour), PumpProfileJSON: `{"name":"b"}`, Formulation: "novolog"},
		{EffectiveFrom: time.Unix(0, 0), PumpProfileJSON: `{"name":"a"}`, Formulation: "fiasp", IsSeed: true},
	} {
		if _, err := InsertDeviceHistory(db, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListDeviceHistory(db)
	if err != nil || len(got) != 2 {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if !got[0].IsSeed || got[0].Formulation != "fiasp" || !got[1].EffectiveFrom.Equal(base.Add(48*time.Hour)) {
		t.Fatalf("unexpected order/roundtrip: %+v", got)
	}
}
