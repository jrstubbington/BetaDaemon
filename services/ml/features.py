INPUT_DIM = 13
OUTPUT_DIM = 72
TARGET_SCALE = 50.0


def _clamp(val: float, lo: float, hi: float) -> float:
    if val < lo:
        return lo
    if val > hi:
        return hi
    return val


def extract_feature_vector(step: dict) -> list:
    """Convert one 5-minute TimeStep dict into a scaled 13-element feature vector."""
    bg_resid = _clamp(float(step.get("bg_error", 0.0) or 0.0), -250.0, 250.0) / TARGET_SCALE
    carbs = float(step.get("carbs_g", 0.0) or 0.0) / 50.0
    fat = float(step.get("fat_g", 0.0) or 0.0) / 20.0
    protein = float(step.get("protein_g", 0.0) or 0.0) / 25.0
    sugars = float(step.get("sugars_g", 0.0) or 0.0) / 25.0
    fiber = float(step.get("fiber_g", 0.0) or 0.0) / 10.0
    active_insulin = float(step.get("active_insulin", 0.0) or 0.0) / 5.0
    time_sin = float(step.get("time_sin", 0.0) or 0.0)
    time_cos = float(step.get("time_cos", 0.0) or 0.0)
    tsm = _clamp(float(step.get("time_since_meal", 0.0) or 0.0), 0.0, 720.0) / 360.0
    symp_sigma = float(step.get("symp_sigma", 0.0) or 0.0)
    symp_tolerance = float(step.get("symp_tolerance", 0.0) or 0.0)
    hours_since_dose = _clamp(float(step.get("hours_since_dose", 48.0) if step.get("hours_since_dose") is not None else 48.0), 0.0, 48.0) / 24.0
    return [
        bg_resid,
        carbs,
        fat,
        protein,
        sugars,
        fiber,
        active_insulin,
        time_sin,
        time_cos,
        tsm,
        symp_sigma,
        symp_tolerance,
        hours_since_dose,
    ]


def extract_sequence(history: list) -> list:
    return [extract_feature_vector(step) for step in history]
