package optimizer

import (
	"math"
	"testing"
)

func TestShouldPromoteWithRateGuard(t *testing.T) {
	// Prove old composite CVScore (77.86 -> 77.30) diluted Subject 21's real
	// +2.37 mg/dL (+3.33%) CVRMSE improvement into a false rejection.
	if ShouldPromote(77.86, 77.30) {
		t.Fatalf("expected diluted composite CVScore 77.86->77.30 to fail raw ShouldPromote")
	}

	cases := []struct {
		name         string
		champRMSE    float64
		chalRMSE     float64
		champRateMAE float64
		chalRateMAE  float64
		want         bool
	}{
		{
			name:         "azt1d_subject21_dilution_promotes",
			champRMSE:    70.99,
			chalRMSE:     68.63,
			champRateMAE: 0.800,
			chalRateMAE:  0.799,
			want:         true,
		},
		{
			name:         "azt1d_subject25_promotes",
			champRMSE:    57.82,
			chalRMSE:     56.31,
			champRateMAE: 0.828,
			chalRateMAE:  0.829,
			want:         true,
		},
		{
			name:         "rate_mae_regression_rejected",
			champRMSE:    70.99,
			chalRMSE:     65.00,
			champRateMAE: 0.800,
			chalRateMAE:  0.825,
			want:         false,
		},
		{
			name:         "rate_mae_exact_tolerance_promotes",
			champRMSE:    70.99,
			chalRMSE:     68.63,
			champRateMAE: 0.800,
			chalRateMAE:  0.820,
			want:         true,
		},
		{
			name:         "rate_mae_just_over_tolerance_rejected",
			champRMSE:    70.99,
			chalRMSE:     68.63,
			champRateMAE: 0.800,
			chalRateMAE:  0.821,
			want:         false,
		},
		{
			name:         "sub_threshold_rmse_rejected",
			champRMSE:    38.63,
			chalRMSE:     38.06,
			champRateMAE: 0.560,
			chalRateMAE:  0.560,
			want:         false,
		},
		{
			name:         "nan_champ_rmse_rejected",
			champRMSE:    math.NaN(),
			chalRMSE:     68.63,
			champRateMAE: 0.800,
			chalRateMAE:  0.799,
			want:         false,
		},
		{
			name:         "nan_chal_rate_rejected",
			champRMSE:    70.99,
			chalRMSE:     68.63,
			champRateMAE: 0.800,
			chalRateMAE:  math.NaN(),
			want:         false,
		},
		{
			name:         "inf_champ_rate_rejected",
			champRMSE:    70.99,
			chalRMSE:     68.63,
			champRateMAE: math.Inf(1),
			chalRateMAE:  0.799,
			want:         false,
		},
		{
			name:         "inf_chal_rate_rejected",
			champRMSE:    70.99,
			chalRMSE:     68.63,
			champRateMAE: 0.800,
			chalRateMAE:  math.Inf(-1),
			want:         false,
		},
		{
			name:         "non_positive_rmse_rejected",
			champRMSE:    0.0,
			chalRMSE:     -1.0,
			champRateMAE: 0.800,
			chalRateMAE:  0.799,
			want:         false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldPromoteWithRateGuard(tc.champRMSE, tc.chalRMSE, tc.champRateMAE, tc.chalRateMAE)
			if got != tc.want {
				t.Fatalf("ShouldPromoteWithRateGuard(rmse %.2f->%.2f, rate %.3f->%.3f) = %v, want %v",
					tc.champRMSE, tc.chalRMSE, tc.champRateMAE, tc.chalRateMAE, got, tc.want)
			}
		})
	}

	// Verify flat mean-hugging vs tracking sine wave behavior under the new gate.
	const n = 72
	actual := make([]float64, n)
	flat := make([]float64, n)
	tracker := make([]float64, n)
	for i := 0; i < n; i++ {
		actual[i] = 150.0 + 80.0*math.Sin(float64(i)*0.22)
		flat[i] = 150.0
		tracker[i] = 150.0 + 76.0*math.Sin(float64(i-1)*0.22)
	}
	_, flatRMSE, flatRateMAE, _ := ComputeMAPObjectiveLoss(flat, actual, CVDerivativeLossWeight)
	_, trackRMSE, trackRateMAE, _ := ComputeMAPObjectiveLoss(tracker, actual, CVDerivativeLossWeight)
	if !ShouldPromoteWithRateGuard(flatRMSE, trackRMSE, flatRateMAE, trackRateMAE) {
		t.Fatalf("expected tracking candidate (RMSE=%.2f rate=%.3f) to promote over flat (RMSE=%.2f rate=%.3f)",
			trackRMSE, trackRateMAE, flatRMSE, flatRateMAE)
	}
	if ShouldPromoteWithRateGuard(trackRMSE, flatRMSE, trackRateMAE, flatRateMAE) {
		t.Fatalf("flat candidate (RMSE=%.2f rate=%.3f) must never promote over tracking (RMSE=%.2f rate=%.3f)",
			flatRMSE, flatRateMAE, trackRMSE, trackRateMAE)
	}
}
