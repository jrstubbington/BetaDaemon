package glucose

// NormalizeSource maps a stored bg_readings.source string to a normalized
// Kind and censor side:
//
//	"cgm"            -> CGM, uncensored
//	"fingerstick"    -> BGM, uncensored
//	"fingerstick_hi" -> BGM, high-censored
//	"" (DB default)  -> CGM, uncensored
//	anything else    -> CGM, uncensored
//
// Unknown sources fall back to CGM because every legacy row predates the
// source column and defaults to 'cgm'.
func NormalizeSource(s string) (Kind, CensorSide) {
	switch s {
	case SourceFingerstick:
		return KindBGM, CensorNone
	case SourceFingerstickHI:
		return KindBGM, CensorHigh
	default:
		return KindCGM, CensorNone
	}
}
