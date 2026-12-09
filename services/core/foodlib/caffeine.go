package foodlib

import (
	"math"
	"strings"
)

// InferDefaultCaffeineMg estimates caffeine content (mg per serving) from a
// food or drink name when explicit caffeine metadata is not provided.
func InferDefaultCaffeineMg(name string) float64 {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return 0
	}
	if strings.Contains(s, "decaf") ||
		strings.Contains(s, "caffeine-free") ||
		strings.Contains(s, "caffeine free") {
		return 0
	}

	switch {
	case strings.Contains(s, "single espresso") || strings.Contains(s, "1 shot espresso"):
		return 65
	case strings.Contains(s, "espresso") ||
		strings.Contains(s, "cold brew") ||
		strings.Contains(s, "americano") ||
		strings.Contains(s, "latte") ||
		strings.Contains(s, "cappuccino") ||
		strings.Contains(s, "macchiato") ||
		strings.Contains(s, "coffee"):
		return 130
	case strings.Contains(s, "diet coke") || strings.Contains(s, "diet coca-cola"):
		return 46
	case strings.Contains(s, "coke zero") || strings.Contains(s, "coca-cola") || strings.Contains(s, "coke"):
		return 34
	case strings.Contains(s, "diet pepsi") || strings.Contains(s, "pepsi"):
		return 38
	case strings.Contains(s, "mountain dew"):
		return 54
	case strings.Contains(s, "dr pepper"):
		return 41
	case strings.Contains(s, "celsius") || strings.Contains(s, "bang") || strings.Contains(s, "reign"):
		return 200
	case strings.Contains(s, "monster"):
		return 160
	case strings.Contains(s, "red bull"):
		return 80
	case strings.Contains(s, "matcha"):
		return 70
	case strings.Contains(s, "black tea") || strings.Contains(s, "chai") || strings.Contains(s, "earl grey"):
		return 47
	case strings.Contains(s, "green tea"):
		return 28
	default:
		return 0
	}
}

func sanitizeCaffeineMg(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	return math.Round(v*10.0) / 10.0
}
