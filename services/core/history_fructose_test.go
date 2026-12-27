package main

import (
	"math"
	"testing"

	"betadaemon/core/mpc"
)

func TestEstimateFoodFructoseShareAndSpread(t *testing.T) {
	cases := []struct {
		name, ingr string
		want       float64
	}{
		{"Whole Milk", "milk, vitamin D3", 0.00},
		{"Plain Greek Yogurt", "cultured pasteurized grade A milk", 0.00},
		{"Aloha Pineapple Smoothie", "pineapple, banana, mango", 0.55},
		{"Powerade", "water, high fructose corn syrup", 0.55},
		{"Milk Chocolate Cookie", "enriched flour, sugar, milk", 0.50},
		{"White Rice", "long grain white rice", 0.50},
	}
	for _, tc := range cases {
		if got := EstimateFoodFructoseShare(tc.name, tc.ingr); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("EstimateFoodFructoseShare(%q, %q) = %.2f, want %.2f", tc.name, tc.ingr, got, tc.want)
		}
	}

	hist := make([]mpc.TimeStep, 6)
	hist[0] = mpc.TimeStep{
		CarbsG:               60.0,
		SugarsG:              40.0,
		MealFructoseShare:    0.55,
		HasMealFructoseShare: true,
	}
	spread := spreadMealMacros(hist)
	if !spread[0].HasMealFructoseShare || math.Abs(spread[0].MealFructoseShare-0.55) > 1e-9 {
		t.Fatalf("bucket 0 fructose share mismatch: has=%v share=%.4f", spread[0].HasMealFructoseShare, spread[0].MealFructoseShare)
	}
	if spread[1].CarbsG > 0 && (!spread[1].HasMealFructoseShare || math.Abs(spread[1].MealFructoseShare-0.55) > 1e-9) {
		t.Fatalf("bucket 1 should propagate fructose share: has=%v share=%.4f", spread[1].HasMealFructoseShare, spread[1].MealFructoseShare)
	}
	if spread[5].CarbsG == 0 && (spread[5].HasMealFructoseShare || spread[5].MealFructoseShare != 0) {
		t.Fatalf("empty trailing bucket should have zero fructose share: has=%v share=%.4f", spread[5].HasMealFructoseShare, spread[5].MealFructoseShare)
	}
}
