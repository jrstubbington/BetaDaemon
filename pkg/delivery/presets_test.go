package delivery

import "testing"

// TestPresetsAreDesignDefaults verifies the structural invariants of the
// data-only presets. Numeric values are design defaults that must still be
// verified against device documentation (see presets.go), so only the
// invariants that drive optimizer selection are pinned here.
func TestPresetsAreDesignDefaults(t *testing.T) {
	omni := Omnipod5()
	if omni.Modality != ModalityPatchPump {
		t.Errorf("Omnipod5().Modality = %q, want %q", omni.Modality, ModalityPatchPump)
	}
	if !omni.SupportsAutoBasal || !omni.AutoModeDisablesExtended {
		t.Errorf("Omnipod5() auto-basal = (%v, %v), want (true, true)", omni.SupportsAutoBasal, omni.AutoModeDisablesExtended)
	}
	if omni.BolusStepU != 0.05 {
		t.Errorf("Omnipod5().BolusStepU = %v, want 0.05", omni.BolusStepU)
	}
	if omni.ExtendedStepMin != 30 {
		t.Errorf("Omnipod5().ExtendedStepMin = %d, want 30 (manual-mode extended steps)", omni.ExtendedStepMin)
	}
	if omni.AllowRapidDuringExtended {
		t.Error("Omnipod5().AllowRapidDuringExtended = true, want false (no rapid overlap)")
	}

	tandem := TandemTSlim()
	if tandem.Modality != ModalityTubePump {
		t.Errorf("TandemTSlim().Modality = %q, want %q", tandem.Modality, ModalityTubePump)
	}
	if !tandem.SupportsAutoBasal {
		t.Error("TandemTSlim().SupportsAutoBasal = false, want true")
	}
	if !tandem.SupportsExtended {
		t.Error("TandemTSlim().SupportsExtended = false, want true")
	}
	if tandem.BolusStepU != 0.01 {
		t.Errorf("TandemTSlim().BolusStepU = %v, want 0.01", tandem.BolusStepU)
	}

	mdi := MDI()
	if mdi.Modality != ModalityMDI {
		t.Errorf("MDI().Modality = %q, want %q", mdi.Modality, ModalityMDI)
	}
	if mdi.SupportsExtended {
		t.Error("MDI().SupportsExtended = true, want false (split bolus only)")
	}
	if mdi.SupportsAutoBasal {
		t.Error("MDI().SupportsAutoBasal = true, want false")
	}
	if mdi.SiteLifeHours != 0 {
		t.Errorf("MDI().SiteLifeHours = %v, want 0 (no site tracking)", mdi.SiteLifeHours)
	}
	if mdi.BolusStepU < DefaultProfile().BolusStepU {
		t.Errorf("MDI().BolusStepU = %v, want coarse step >= default %v", mdi.BolusStepU, DefaultProfile().BolusStepU)
	}
}

// TestPresetsDoNotAffectDefault verifies preset construction leaves the
// default profile untouched and that each call returns an independent copy.
func TestPresetsDoNotAffectDefault(t *testing.T) {
	_ = Omnipod5()
	_ = TandemTSlim()
	_ = MDI()
	if p := DefaultProfile(); p.MaxBolusU != 30 || p.BolusStepU != 0.1 || p.SiteLifeHours != 168 {
		t.Errorf("DefaultProfile() changed after preset construction: %+v", p)
	}

	mdi := MDI()
	mdi.MaxBolusU = 999
	if again := MDI(); again.MaxBolusU == 999 {
		t.Error("MDI() returned a shared value; presets must return independent copies")
	}
}

func TestFormulationByName(t *testing.T) {
	for _, n := range []string{"fiasp", "NovoLog", " humalog "} {
		f, ok := FormulationByName(n)
		if !ok || f.PeakMin <= 0 || f.DIAMin <= f.PeakMin {
			t.Fatalf("FormulationByName(%q) = %+v, %v", n, f, ok)
		}
	}
	if f, _ := FormulationByName("fiasp"); f != Fiasp() {
		t.Fatalf("fiasp must equal Fiasp() (golden constants)")
	}
	if _, ok := FormulationByName("nope"); ok {
		t.Fatal("unknown formulation must not resolve")
	}
}

func TestProfileByName(t *testing.T) {
	cases := map[string]PumpProfile{
		"default": DefaultProfile(), "omnipod-5": Omnipod5(),
		"tandem-t-slim": TandemTSlim(), "mdi": MDI(),
	}
	for n, want := range cases {
		got, ok := ProfileByName(n)
		if !ok || got != want {
			t.Fatalf("ProfileByName(%q) = %+v, %v", n, got, ok)
		}
	}
	if _, ok := ProfileByName("nope"); ok {
		t.Fatal("unknown profile must not resolve")
	}
}
