package stubbington

import (
	"math"
	"testing"

	"betadaemon/core/solver"
)

func TestChunkInvariantLipidBound(t *testing.T) {
	const (
		carbs   = 204.0
		sugars  = 12.0
		fat     = 81.0
		protein = 56.0
		fiber   = 8.0
		gi      = 65.0
	)
	solidG := (carbs - sugars) + protein + fiber

	// 1. Single-shot unchunked meal ingestion
	mSingle := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mSingle.SetWallClockHour(13.0)
	mSingle.AddMeal(carbs, sugars, fat, protein, fiber, gi)
	singlePeakLipid := mSingle.State[StateQsto_LipidBound] / 1000.0
	if singlePeakLipid <= 60.0 {
		t.Fatalf("expected single-shot StateQsto_LipidBound > 60g on 81g fat meal, got %.2fg", singlePeakLipid)
	}
	for min := 0; min < 240; min++ {
		next := solver.Integrate(float64(min), mSingle.GetStateVector(), 1.0, mSingle.Equations)
		mSingle.SetStateVector(next)
		mSingle.AdvanceWallClock(1.0)
	}

	// 2. 17 one-minute chunks using AddMealChunk (PredictScheduleFast / FutureSchedule path)
	mChunk17 := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mChunk17.SetWallClockHour(13.0)
	var chunkPeakLipid float64
	for min := 0; min < 240; min++ {
		if min < 17 {
			f := 1.0 / 17.0
			mChunk17.AddMealChunk(carbs*f, sugars*f, fat*f, protein*f, fiber*f, gi, fat, solidG)
			if lb := mChunk17.State[StateQsto_LipidBound] / 1000.0; lb > chunkPeakLipid {
				chunkPeakLipid = lb
			}
		}
		next := solver.Integrate(float64(min), mChunk17.GetStateVector(), 1.0, mChunk17.Equations)
		mChunk17.SetStateVector(next)
		mChunk17.AdvanceWallClock(1.0)
	}
	if chunkPeakLipid <= 60.0 {
		t.Fatalf("expected 17-chunk AddMealChunk StateQsto_LipidBound > 60g (previously 0g!), got %.2fg", chunkPeakLipid)
	}
	// Under LipidBoundReleaseScale=3.0 and VG=1.424 (H2_C3_Hep84), the ~8-minute mean
	// meal-time offset of 17-minute chunking on an unbolused 204g carb (~714 mg/dL) meal
	// shifts 4h BG by ~20.6 mg/dL (~2.9%, preserving <=3.5% relative parity).
	if math.Abs(mSingle.GetBG()-mChunk17.GetBG()) > 25.0 {
		t.Fatalf("expected 4h BG parity between single-shot (%.1f) and 17-chunk (%.1f)", mSingle.GetBG(), mChunk17.GetBG())
	}

	// 3. Legacy 6-arg chunked caller (simulating spreadMealMacros over four 5-min steps)
	mLegacy4 := NewStubbingtonModel(81.87, 110.0, 0.75, 360.0)
	mLegacy4.SetWallClockHour(13.0)
	var legacyPeakLipid float64
	for step := 0; step < 48; step++ {
		if step < 4 {
			f := 1.0 / 4.0
			mLegacy4.AddMeal(carbs*f, sugars*f, fat*f, protein*f, fiber*f, gi)
			if lb := mLegacy4.State[StateQsto_LipidBound] / 1000.0; lb > legacyPeakLipid {
				legacyPeakLipid = lb
			}
		}
		for sub := 0; sub < 5; sub++ {
			next := solver.Integrate(float64(sub), mLegacy4.GetStateVector(), 1.0, mLegacy4.Equations)
			mLegacy4.SetStateVector(next)
			mLegacy4.AdvanceWallClock(1.0)
		}
	}
	if legacyPeakLipid <= 35.0 {
		t.Fatalf("expected 4-step 6-arg AddMeal StateQsto_LipidBound > 35g via cumulative stomach fat, got %.2fg", legacyPeakLipid)
	}
}
