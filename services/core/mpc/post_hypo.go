package mpc

import (
	"fmt"
	"math"
	"time"
)

// Post-hypoglycemia rescue-carb attenuation constants.
const (
	PostHypoWindowMin          = 180.0
	PostHypoRecoveryLockoutMin = 90.0
	PostHypoMealLockoutMin     = 45.0
	PostHypoRecoveryBGMax      = 150.0
	PostHypoModerateBG         = 70.0
	PostHypoSevereBG           = 55.0
	PostHypoBGFloor            = 100.0
	PostHypoModerateAllowG     = 15.0
	PostHypoSevereAllowG       = 30.0
	// Nadir at/below which the full severe allowance applies.
	postHypoFullSevereBG = 40.0
	PostHypoBaseFactor   = 0.65
	PostHypoStrictFactor = 0.50
)

// HypoReading is a minimal glucose sample used to detect a recent low.
type HypoReading struct {
	Time  time.Time
	Value float64
}

// PostHypoGuard is the structured post-hypo guard exposed to the API/UI.
type PostHypoGuard struct {
	Active              bool    `json:"active"`
	NadirMgDl           float64 `json:"nadir_mg_dl"`
	RescueCarbsDeducted float64 `json:"rescue_carbs_deducted_g"`
	AttenuationFactor   float64 `json:"attenuation_factor"`
	// Held is true when the floor or recovery lockout forced the recommendation to 0 U.
	Held   bool   `json:"held"`
	Reason string `json:"reason"`
	// DoseScale is the multiplier applied to the optimizer schedule (internal).
	DoseScale float64 `json:"dose_scale"`
	// DoseCapU caps the total recommended bolus (0 = no cap) (internal).
	DoseCapU float64 `json:"dose_cap_u"`
}

// RescueAllowanceG returns the rescue-carb allowance for a nadir:
// 0 when nadir >= 70, 15 g at 55–70, scaling linearly to 30 g at <=40 mg/dL.
func RescueAllowanceG(nadir float64) float64 {
	if nadir >= PostHypoModerateBG {
		return 0
	}
	if nadir >= PostHypoSevereBG {
		return PostHypoModerateAllowG
	}
	frac := (PostHypoSevereBG - nadir) / (PostHypoSevereBG - postHypoFullSevereBG)
	frac = math.Max(0, math.Min(1, frac))
	return PostHypoModerateAllowG + frac*(PostHypoSevereAllowG-PostHypoModerateAllowG)
}

// EvaluatePostHypo inspects readings in the 180 min before now and returns the
// guard. Inactive (zero-value apart from Active=false, DoseScale=1) when no
// reading < 70 mg/dL occurred, so normal optimizer behavior is unchanged.
// currentBG is the estimated current BG; icr (g/U) may be 0 to skip the cap.
func EvaluatePostHypo(readings []HypoReading, now time.Time, currentBG, carbsG, icr float64, hasCGM, overnight bool) PostHypoGuard {
	return EvaluatePostHypoWithContext(readings, now, currentBG, carbsG, 0, icr, hasCGM, overnight)
}

// EvaluatePostHypoWithContext extends EvaluatePostHypo with recently logged
// rescue carbs (e.g., meals logged since the hypo nadir) and hard recovery
// lockouts so 0g optimization requests can never bypass post-hypo protection.
func EvaluatePostHypoWithContext(readings []HypoReading, now time.Time, currentBG, enteredCarbsG, recentLoggedCarbsG, icr float64, hasCGM, overnight bool) PostHypoGuard {
	g := PostHypoGuard{DoseScale: 1}
	nadir := math.Inf(1)
	lastHypoAgeMin := math.Inf(1)
	for _, r := range readings {
		age := now.Sub(r.Time).Minutes()
		if age < 0 || age > PostHypoWindowMin || r.Value <= 0 {
			continue
		}
		if r.Value < nadir {
			nadir = r.Value
		}
		if r.Value < PostHypoModerateBG && age < lastHypoAgeMin {
			lastHypoAgeMin = age
		}
	}
	if nadir >= PostHypoModerateBG || math.IsInf(nadir, 1) {
		return g
	}
	g.Active = true
	g.NadirMgDl = nadir
	g.AttenuationFactor = PostHypoBaseFactor
	if !hasCGM || overnight {
		g.AttenuationFactor = PostHypoStrictFactor
	}

	if currentBG < PostHypoBGFloor {
		g.Held = true
		g.DoseScale = 0
		g.AttenuationFactor = 0
		g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL) and BG is %.0f mg/dL (<%.0f). Bolus held at 0 U until BG is confirmed rising above %.0f.",
			nadir, currentBG, PostHypoBGFloor, PostHypoBGFloor)
		return g
	}

	if enteredCarbsG <= 0 && lastHypoAgeMin <= PostHypoRecoveryLockoutMin && currentBG < PostHypoRecoveryBGMax {
		g.Held = true
		g.DoseScale = 0
		g.AttenuationFactor = 0
		g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL, %.0f min ago) and BG is %.0f mg/dL (<%.0f). Correction bolus held at 0 U during post-hypo recovery.",
			nadir, lastHypoAgeMin, currentBG, PostHypoRecoveryBGMax)
		return g
	}

	if enteredCarbsG > 0 && lastHypoAgeMin <= PostHypoMealLockoutMin && currentBG < PostHypoRecoveryBGMax {
		g.Held = true
		g.DoseScale = 0
		g.AttenuationFactor = 0
		g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL, %.0f min ago) and BG is %.0f mg/dL (<%.0f). Meal bolus held at 0 U during acute post-hypo recovery.",
			nadir, lastHypoAgeMin, currentBG, PostHypoRecoveryBGMax)
		return g
	}

	why := ""
	if !hasCGM {
		why = " (no active CGM: stricter)"
	} else if overnight {
		why = " (overnight: stricter)"
	}

	if enteredCarbsG <= 0 {
		g.DoseScale = g.AttenuationFactor
		if recentLoggedCarbsG > 0 {
			g.RescueCarbsDeducted = math.Min(RescueAllowanceG(nadir), recentLoggedCarbsG)
			effCarbs := (recentLoggedCarbsG - g.RescueCarbsDeducted) * g.AttenuationFactor
			if effCarbs <= 0 {
				g.Held = true
				g.DoseScale = 0
				g.AttenuationFactor = 0
				g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL): %.0f g recently logged carbs treated as rescue carbs; bolus held at 0 U%s.",
					nadir, g.RescueCarbsDeducted, why)
				return g
			}
			if icr > 0 {
				g.DoseCapU = effCarbs / icr
			}
			g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL): %.0f g recently logged carbs treated as rescue carbs and excluded; dosing attenuated to %.0f%%%s.",
				nadir, g.RescueCarbsDeducted, g.AttenuationFactor*100, why)
			return g
		}
		g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL) within 180 min; no carbs entered, dosing attenuated to %.0f%%%s.",
			nadir, g.AttenuationFactor*100, why)
		return g
	}

	allow := RescueAllowanceG(nadir)
	if recentLoggedCarbsG > 0 {
		g.RescueCarbsDeducted = math.Min(allow, enteredCarbsG+recentLoggedCarbsG)
		remAllow := math.Max(0, allow-recentLoggedCarbsG)
		effective := math.Max(0, enteredCarbsG-remAllow) * g.AttenuationFactor
		g.DoseScale = effective / enteredCarbsG
		if icr > 0 {
			g.DoseCapU = effective / icr
		}
	} else {
		g.RescueCarbsDeducted = math.Min(allow, enteredCarbsG)
		effective := (enteredCarbsG - g.RescueCarbsDeducted) * g.AttenuationFactor
		g.DoseScale = effective / enteredCarbsG
		if icr > 0 {
			g.DoseCapU = effective / icr
		}
	}
	g.Reason = fmt.Sprintf("Recent low (nadir %.0f mg/dL): %.0f g treated as rescue carbs and excluded; remaining carbs covered at %.0f%%%s to avoid a secondary crash on depleted glycogen.",
		nadir, g.RescueCarbsDeducted, g.AttenuationFactor*100, why)
	return g
}
