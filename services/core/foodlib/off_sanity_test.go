package foodlib

import (
	"reflect"
	"testing"
)

func f64Ptr(v float64) *float64 { return &v }

func TestSanityCheckOFFProduct(t *testing.T) {
	tests := []struct {
		name       string
		product    OFFProduct
		wantCodes  []string
	}{
		{
			name: "clean payload has no issues",
			product: OFFProduct{
				ServingWeightG: f64Ptr(39),
				CarbsG:         25,
				SugarG:         2,
				FiberG:         1,
				FatG:           8,
				ProteinG:       4,
				Kcal:           f64Ptr(196), // 25*4 + 4*4 + 8*9 = 192, ~2% drift
			},
			wantCodes: nil,
		},
		{
			name: "atwater drift beyond 20 percent",
			product: OFFProduct{
				ServingWeightG: f64Ptr(50),
				CarbsG:         30,
				SugarG:         5,
				FiberG:         2,
				FatG:           10,
				ProteinG:       6,
				Kcal:           f64Ptr(400), // atwater = 30*4+6*4+10*9 = 246, 38% drift
			},
			wantCodes: []string{SanityCodeAtwaterDrift},
		},
		{
			name: "low calorie rounding edge skipped",
			product: OFFProduct{
				ServingWeightG: f64Ptr(10),
				CarbsG:         2,
				SugarG:         1,
				FiberG:         0,
				FatG:           0.5,
				ProteinG:       0.5,
				Kcal:           f64Ptr(10), // atwater = 2*4+0.5*4+0.5*9 = 16.5, but kcal < 20 floor
			},
			wantCodes: nil,
		},
		{
			name: "zero energy with substantial macros",
			product: OFFProduct{
				ServingWeightG: f64Ptr(40),
				CarbsG:         20,
				SugarG:         4,
				FiberG:         1,
				FatG:           5,
				ProteinG:       3,
				Kcal:           f64Ptr(0), // atwater = 20*4+3*4+5*9 = 127 >= 20
			},
			wantCodes: []string{SanityCodeAtwaterDrift},
		},
		{
			name: "sugars exceed carbs",
			product: OFFProduct{
				ServingWeightG: f64Ptr(30),
				CarbsG:         10,
				SugarG:         12,
				FiberG:         1,
				FatG:           2,
				ProteinG:       2,
			},
			wantCodes: []string{SanityCodeSugarsExceedCarbs},
		},
		{
			name: "fiber exceeds carbs",
			product: OFFProduct{
				ServingWeightG: f64Ptr(30),
				CarbsG:         5,
				SugarG:         2,
				FiberG:         7,
				FatG:           2,
				ProteinG:       2,
			},
			wantCodes: []string{SanityCodeFiberExceedsCarbs},
		},
		{
			name: "saturated fat exceeds total fat",
			product: OFFProduct{
				ServingWeightG: f64Ptr(30),
				CarbsG:         10,
				SugarG:         2,
				FiberG:         1,
				FatG:           3,
				ProteinG:       2,
				SaturatedFatG:  f64Ptr(4),
			},
			wantCodes: []string{SanityCodeSaturatedFatExceedsFat},
		},
		{
			name:       "missing serving size",
			product:    OFFProduct{CarbsG: 10, SugarG: 2, FiberG: 1, FatG: 2, ProteinG: 2},
			wantCodes:  []string{SanityCodeMissingServingSize},
		},
		{
			name: "suspicious zero macros with real energy",
			product: OFFProduct{
				ServingWeightG: f64Ptr(30),
				CarbsG:         0,
				SugarG:         0,
				FiberG:         0,
				FatG:           0,
				ProteinG:       0,
				Kcal:           f64Ptr(100),
			},
			// kcal > 50 with zero macros trips suspicious_zero_macros, and
			// reported 100 vs Atwater 0 also exceeds the 20% drift band.
			wantCodes: []string{SanityCodeSuspiciousZeroMacros, SanityCodeAtwaterDrift},
		},
		{
			name: "kcal 40 with zero macros below energy threshold",
			product: OFFProduct{
				ServingWeightG: f64Ptr(30),
				CarbsG:         0,
				SugarG:         0,
				FiberG:         0,
				FatG:           0,
				ProteinG:       0,
				Kcal:           f64Ptr(40), // <= 50: no suspicious_zero_macros issue
			},
			// The 50 kcal suspicious-zero threshold does not apply here, but
			// reported 40 kcal vs Atwater 0 still drifts beyond 20%.
			wantCodes: []string{SanityCodeAtwaterDrift},
		},
		{
			name: "kcal 40 with zero macros and no energy reported",
			product: OFFProduct{
				ServingWeightG: f64Ptr(30),
				CarbsG:         0,
				SugarG:         0,
				FiberG:         0,
				FatG:           0,
				ProteinG:       0,
			},
			wantCodes: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanityCheckOFFProduct(tc.product)
			gotCodes := OFFSanityIssueCodes(got)
			if len(gotCodes) == 0 {
				gotCodes = nil
			}
			if len(tc.wantCodes) == 0 && len(got) != 0 {
				t.Fatalf("expected no issues, got %v", gotCodes)
			}
			if !reflect.DeepEqual(gotCodes, tc.wantCodes) {
				t.Fatalf("issue codes mismatch:\n got: %v\nwant: %v", gotCodes, tc.wantCodes)
			}
			// Codes must appear in stable order.
			for i, issue := range got {
				if issue.Code != gotCodes[i] {
					t.Fatalf("codes out of sync at %d", i)
				}
			}
		})
	}
}

func TestSanityCheckOFFProduct_MultipleIssuesStableOrder(t *testing.T) {
	p := OFFProduct{
		// missing serving size AND sugars exceed carbs AND sat fat exceeds fat.
		CarbsG:        5,
		SugarG:        9,
		FiberG:        1,
		FatG:          2,
		ProteinG:      2,
		SaturatedFatG: f64Ptr(3),
	}
	got := SanityCheckOFFProduct(p)
	want := []string{
		SanityCodeMissingServingSize,
		SanityCodeSugarsExceedCarbs,
		SanityCodeSaturatedFatExceedsFat,
	}
	if !reflect.DeepEqual(OFFSanityIssueCodes(got), want) {
		t.Fatalf("stable order mismatch:\n got: %v\nwant: %v", OFFSanityIssueCodes(got), want)
	}
}

func TestOFFSanityIssueCodes_Empty(t *testing.T) {
	if got := OFFSanityIssueCodes(nil); got != nil {
		t.Fatalf("expected nil for no issues, got %v", got)
	}
	if got := OFFSanityIssueCodes([]OFFSanityIssue{}); got != nil {
		t.Fatalf("expected nil for empty slice, got %v", got)
	}
}