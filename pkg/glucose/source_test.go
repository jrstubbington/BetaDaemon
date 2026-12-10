package glucose

import (
	"testing"
	"time"
)

func TestNormalizeSource(t *testing.T) {
	cases := []struct {
		in     string
		kind   Kind
		censor CensorSide
	}{
		{SourceCGM, KindCGM, CensorNone},
		{"", KindCGM, CensorNone},           // DB column default
		{"CGM", KindCGM, CensorNone},        // unknown (case-sensitive) -> CGM
		{"nightscout", KindCGM, CensorNone}, // unknown provider -> CGM
		{SourceFingerstick, KindBGM, CensorNone},
		{SourceFingerstickHI, KindBGM, CensorHigh},
		{"fingerstick_lo", KindCGM, CensorNone}, // not a stored value; unknown -> CGM
	}
	for _, c := range cases {
		kind, censor := NormalizeSource(c.in)
		if kind != c.kind || censor != c.censor {
			t.Errorf("NormalizeSource(%q) = (%q, %d), want (%q, %d)", c.in, kind, censor, c.kind, c.censor)
		}
	}
}

func TestReadingNormalized(t *testing.T) {
	r := Reading{
		Timestamp: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		ValueMGDL: 250,
		Source:    SourceFingerstickHI,
		Provider:  "manual",
	}
	kind, censor := r.Normalized()
	if kind != KindBGM || censor != CensorHigh {
		t.Errorf("Reading.Normalized() = (%q, %d), want (%q, %d)", kind, censor, KindBGM, CensorHigh)
	}
}
