package foodlib

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func makeTestColorPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 255) / maxInt(w, 1)),
				G: uint8((y * 255) / maxInt(h, 1)),
				B: 180,
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 220, G: 110, B: 45, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestPrepareImageDataURL_PreservesColorAndDownscales(t *testing.T) {
	// Small PNG should remain untouched as PNG data URL.
	smallPNG := makeTestColorPNG(t, 400, 300)
	smallURL, err := PrepareImageDataURL(smallPNG, 1280)
	if err != nil {
		t.Fatalf("PrepareImageDataURL small failed: %v", err)
	}
	if !strings.HasPrefix(smallURL, "data:image/png;base64,") {
		t.Fatalf("expected png data url, got prefix %q", smallURL[:30])
	}

	// Oversized 2560x1920 image should proportionally downscale to 1280x960 in full RGB color.
	largePNG := makeTestColorPNG(t, 2560, 1920)
	largeURL, err := PrepareImageDataURL(largePNG, 1280)
	if err != nil {
		t.Fatalf("PrepareImageDataURL large failed: %v", err)
	}
	if !strings.HasPrefix(largeURL, "data:image/jpeg;base64,") {
		t.Fatalf("expected jpeg data url for resized image")
	}

	b64 := strings.TrimPrefix(largeURL, "data:image/jpeg;base64,")
	rawJPEG, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode resized base64: %v", err)
	}
	decoded, _, err := image.Decode(bytes.NewReader(rawJPEG))
	if err != nil {
		t.Fatalf("decode resized image: %v", err)
	}
	if decoded.Bounds().Dx() != 1280 || decoded.Bounds().Dy() != 960 {
		t.Fatalf("expected 1280x960, got %dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy())
	}

	// Verify color channels are not binarized/grayscale (R, G, B differ across pixels).
	r, g, b, _ := decoded.At(1200, 100).RGBA()
	if r == g && g == b {
		t.Fatalf("expected full-color pixel values, got uniform gray (%d,%d,%d)", r, g, b)
	}
}

func TestVLMClient_ScanLabelCleanAndFencedWithClamp(t *testing.T) {
	smallJPG := makeTestJPEG(t, 200, 200)

	responses := []string{
		`{"name":"HEB Mushroom Pizza","brand":"H-E-B","serving_description":"1 pizza (450g)","serving_weight_g":450,"carbs_g":120,"sugar_g":6,"fiber_g":5,"fat_g":32,"saturated_fat_g":14.5,"sodium_mg":1850,"protein_g":40,"ingredients_text":"Wheat flour, mozzarella cheese, mushrooms","gi_tier":"fast","gi_rationale":"Refined wheat crust.","is_liquid_rescue":false,"confidence":0.92}`,
		"<think>reading label</think>\n```json\n{\"name\":\"Mystery Snack\",\"brand\":\"\",\"serving_description\":\"1 bar\",\"serving_weight_g\":null,\"carbs_g\":20,\"sugar_g\":35,\"fiber_g\":25,\"fat_g\":-2,\"protein_g\":3,\"ingredients_text\":\"oats\",\"gi_tier\":\"rapid\",\"gi_rationale\":\"Sweet bar\",\"is_liquid_rescue\":false,\"confidence\":1.5}\n```",
	}

	var callIdx int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-vl:8b"}]}`))
		case "/chat/completions":
			content := responses[callIdx]
			callIdx++
			resp := map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": content}},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewVLMClient(VLMConfig{
		BaseURL: srv.URL,
		Model:   "qwen3-vl:8b",
		APIKey:  "ollama",
		Timeout: 5 * time.Second,
	})

	reachable, modelAvail := client.CheckHealth(context.Background())
	if !reachable || !modelAvail {
		t.Fatalf("expected CheckHealth=(true, true), got (%v, %v)", reachable, modelAvail)
	}

	// 1) Clean JSON + high-fat clamp (fast -> medium).
	preview1, err := client.ScanLabel(context.Background(), smallJPG, nil)
	if err != nil {
		t.Fatalf("ScanLabel #1 failed: %v", err)
	}
	if preview1.GiTier != TierMedium || preview1.GlycemicIndex != GIMedium || !preview1.GiClamped {
		t.Fatalf("expected pizza clamped to medium/55, got tier=%s gi=%d clamped=%v", preview1.GiTier, preview1.GlycemicIndex, preview1.GiClamped)
	}
	if !strings.Contains(preview1.GiRationale, "Capped from fast to medium") {
		t.Fatalf("expected clamp rationale appended, got %q", preview1.GiRationale)
	}
	if preview1.SaturatedFatG == nil || *preview1.SaturatedFatG != 14.5 {
		t.Fatalf("expected saturated_fat_g=14.5, got %v", preview1.SaturatedFatG)
	}
	if preview1.SodiumMg == nil || *preview1.SodiumMg != 1850 {
		t.Fatalf("expected sodium_mg=1850, got %v", preview1.SodiumMg)
	}
	if preview1.NutriscoreGrade == "" || preview1.NutriscoreSource != NutriScoreSourceComputed {
		t.Fatalf("expected computed nutriscore_grade for pizza, got grade=%q source=%q", preview1.NutriscoreGrade, preview1.NutriscoreSource)
	}

	// 2) Fenced JSON + macro bounds sanitization (sugar<=carbs, fiber<=carbs, fat>=0, confidence<=1, omitted saturated_fat_g/sodium_mg=nil).
	preview2, err := client.ScanLabel(context.Background(), smallJPG, smallJPG)
	if err != nil {
		t.Fatalf("ScanLabel #2 failed: %v", err)
	}
	if preview2.FatG != 0 || preview2.SugarG != 20 || preview2.FiberG != 20 || preview2.Confidence != 1 || preview2.SaturatedFatG != nil || preview2.SodiumMg != nil || preview2.NutriscoreGrade != "" {
		t.Fatalf("expected sanitized bounds, got %+v", preview2)
	}
	// Omitted matrix fields must stay nil / empty for backward compatibility.
	if preview1.SolidLagMin != nil || preview1.MatrixCoupling != nil || preview1.Viscosity != nil || preview1.MatrixSource != "" {
		t.Fatalf("expected nil matrix when omitted from label scan, got lag=%v coup=%v visc=%v src=%q",
			preview1.SolidLagMin, preview1.MatrixCoupling, preview1.Viscosity, preview1.MatrixSource)
	}
}

func TestVLMClient_ScanLabelMatrixCaffeineAndAlcohol(t *testing.T) {
	smallJPG := makeTestJPEG(t, 64, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content := `{"name":"Iced Mocha","brand":"Cafe","serving_description":"1 bottle","serving_weight_g":300,"carbs_g":30,"sugar_g":25,"fiber_g":1,"fat_g":0,"protein_g":4,"caffeine_mg":110,"alcohol_grams":0,"ingredients_text":"coffee, milk, sugar","gi_tier":"fast","gi_rationale":"sweet coffee","physical_form":"liquid","solid_lag_min":18,"matrix_coupling":0.8,"viscosity":0.14,"matrix_rationale":"Thin sweet coffee drink.","is_liquid_rescue":false,"confidence":0.9}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": content}},
			},
		})
	}))
	defer srv.Close()

	client := NewVLMClient(VLMConfig{BaseURL: srv.URL, Model: "qwen3-vl:8b", Timeout: 5 * time.Second})
	preview, err := client.ScanLabel(context.Background(), smallJPG, nil)
	if err != nil {
		t.Fatalf("ScanLabel failed: %v", err)
	}
	if preview.PhysicalForm != PhysicalFormLiquid {
		t.Errorf("physical_form = %q, want liquid", preview.PhysicalForm)
	}
	if preview.CaffeineMg != 110 || preview.AlcoholGrams != 0 {
		t.Errorf("unexpected forcing fields: caff=%.1f alc=%.1f", preview.CaffeineMg, preview.AlcoholGrams)
	}
	if preview.SolidLagMin == nil || *preview.SolidLagMin > 5.0 {
		t.Errorf("liquid lag should clamp <= 5.0, got %v", preview.SolidLagMin)
	}
	if preview.MatrixCoupling == nil || *preview.MatrixCoupling > 0.15 {
		t.Errorf("fat-free coupling should clamp <= 0.15, got %v", preview.MatrixCoupling)
	}
	if preview.Viscosity == nil || *preview.Viscosity != 0.14 {
		t.Errorf("viscosity = %v, want 0.14", preview.Viscosity)
	}
	if preview.MatrixSource != MatrixSourceLLMScan || preview.MatrixRationale != "Thin sweet coffee drink." {
		t.Errorf("unexpected matrix metadata: src=%q rationale=%q", preview.MatrixSource, preview.MatrixRationale)
	}
}

func TestVLMClient_ScanLabelSodiumParsingAndNutriScore(t *testing.T) {
	smallJPG := makeTestJPEG(t, 64, 64)

	cases := []struct {
		name         string
		sodiumField  string
		wantNil      bool
		wantVal      float64
		wantWorseMin bool
	}{
		{
			name:         "present positive sodium_mg parses and worsens Nutri-Score",
			sodiumField:  `"sodium_mg":1200,`,
			wantVal:      1200,
			wantWorseMin: true,
		},
		{
			name:        "explicit zero sodium_mg parses as 0",
			sodiumField: `"sodium_mg":0,`,
			wantVal:     0,
		},
		{
			name:        "explicit null sodium_mg parses as nil",
			sodiumField: `"sodium_mg":null,`,
			wantNil:     true,
		},
		{
			name:        "omitted sodium_mg parses as nil",
			sodiumField: ``,
			wantNil:     true,
		},
		{
			name:        "negative sodium_mg parses as nil",
			sodiumField: `"sodium_mg":-50,`,
			wantNil:     true,
		},
	}

	var gradesByCase = make(map[string]string)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				content := `{"name":"Savory Crackers","brand":"TestCo","serving_description":"100g","serving_weight_g":100,"carbs_g":20,"sugar_g":1,"fiber_g":4,"fat_g":2,"saturated_fat_g":0.5,` + tc.sodiumField + `"protein_g":6,"ingredients_text":"wheat flour","gi_tier":"medium","gi_rationale":"crackers","is_liquid_rescue":false,"confidence":0.9}`
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]any{"content": content}},
					},
				})
			}))
			defer srv.Close()

			client := NewVLMClient(VLMConfig{BaseURL: srv.URL, Model: "qwen3-vl:8b", Timeout: 5 * time.Second})
			preview, err := client.ScanLabel(context.Background(), smallJPG, nil)
			if err != nil {
				t.Fatalf("ScanLabel failed: %v", err)
			}
			if tc.wantNil {
				if preview.SodiumMg != nil {
					t.Fatalf("expected sodium_mg=nil, got %v", *preview.SodiumMg)
				}
			} else {
				if preview.SodiumMg == nil || *preview.SodiumMg != tc.wantVal {
					t.Fatalf("expected sodium_mg=%v, got %v", tc.wantVal, preview.SodiumMg)
				}
			}
			if preview.NutriscoreGrade == "" || preview.NutriscoreSource != NutriScoreSourceComputed {
				t.Fatalf("expected computed nutriscore, got grade=%q source=%q", preview.NutriscoreGrade, preview.NutriscoreSource)
			}
			gradesByCase[tc.name] = preview.NutriscoreGrade
		})
	}

	highSodGrade := gradesByCase["present positive sodium_mg parses and worsens Nutri-Score"]
	zeroSodGrade := gradesByCase["explicit zero sodium_mg parses as 0"]
	nullSodGrade := gradesByCase["explicit null sodium_mg parses as nil"]
	if highSodGrade <= zeroSodGrade || highSodGrade <= nullSodGrade {
		t.Fatalf("expected high sodium Nutri-Score (%q) to be strictly worse than zero (%q) and null (%q)", highSodGrade, zeroSodGrade, nullSodGrade)
	}
}

func TestVLMClient_UnreachableAndMissingModelErrors(t *testing.T) {
	smallJPG := makeTestJPEG(t, 64, 64)

	// Unreachable host (closed test server).
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	unreachableClient := NewVLMClient(VLMConfig{
		BaseURL: closedURL,
		Model:   "qwen3-vl:8b",
		Timeout: 2 * time.Second,
	})
	reachable, _ := unreachableClient.CheckHealth(context.Background())
	if reachable {
		t.Fatalf("expected unreachable health check to return false")
	}

	_, err := unreachableClient.ScanLabel(context.Background(), smallJPG, nil)
	var vlmErr *VLMError
	if !errors.As(err, &vlmErr) || vlmErr.HTTPStatus != http.StatusServiceUnavailable || vlmErr.Code != "vlm_unreachable" {
		t.Fatalf("expected vlm_unreachable 503 error, got %v", err)
	}
	if !strings.Contains(vlmErr.Message, "ensure Ollama is running") {
		t.Fatalf("expected actionable Ollama message, got %q", vlmErr.Message)
	}

	// Missing model (404 from /chat/completions).
	missingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"model 'qwen3-vl:8b' not found"}`))
	}))
	defer missingSrv.Close()

	missingClient := NewVLMClient(VLMConfig{
		BaseURL: missingSrv.URL,
		Model:   "qwen3-vl:8b",
		Timeout: 2 * time.Second,
	})
	_, err = missingClient.ScanLabel(context.Background(), smallJPG, nil)
	if !errors.As(err, &vlmErr) || vlmErr.HTTPStatus != http.StatusServiceUnavailable || vlmErr.Code != "vlm_model_missing" {
		t.Fatalf("expected vlm_model_missing 503 error, got %v", err)
	}
}

func TestVLMClient_TimeoutResolutionFromEnv(t *testing.T) {
	cases := []struct {
		name     string
		envValue string
		want     time.Duration
	}{
		{"unset defaults to 180s", "", 180 * time.Second},
		{"override 90s", "90", 90 * time.Second},
		{"zero falls back to 180s", "0", 180 * time.Second},
		{"negative falls back to 180s", "-5", 180 * time.Second},
		{"unparseable falls back to 180s", "abc", 180 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FOODLIB_VLM_TIMEOUT_SEC", tc.envValue)
			client := NewVLMClientFromEnv()
			if got := client.Config().Timeout; got != tc.want {
				t.Fatalf("resolved timeout = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVLMClient_ScanLabelRequestPayloadAndReasoningTolerance(t *testing.T) {
	smallJPG := makeTestJPEG(t, 64, 64)

	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			return
		}
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
			return
		}
		// OpenAI-style envelope; `reasoning` returned as a separate field must
		// not disturb `content` parsing.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{
					"content":   `{"name":"Test Bar","brand":"Acme","serving_description":"1 bar","carbs_g":12,"sugar_g":4,"fiber_g":2,"fat_g":3,"protein_g":2,"ingredients_text":"oats","gi_tier":"slow","gi_rationale":"oats","is_liquid_rescue":false,"confidence":0.9}`,
					"reasoning": "internal chain of thought that must be ignored",
				}},
			},
		})
	}))
	defer srv.Close()

	client := NewVLMClient(VLMConfig{BaseURL: srv.URL, Model: "qwen3-vl:8b", Timeout: 5 * time.Second})
	preview, err := client.ScanLabel(context.Background(), smallJPG, nil)
	if err != nil {
		t.Fatalf("ScanLabel failed: %v", err)
	}
	if preview.Name != "Test Bar" || preview.CarbsG != 12 || preview.GiTier != TierSlow {
		t.Fatalf("expected parsed label unchanged, got %+v", preview)
	}

	if gotBody["model"] != "qwen3-vl:8b" {
		t.Fatalf("expected model in payload, got %v", gotBody["model"])
	}
	// `think` is a native /api/chat field that the OpenAI-compatible
	// /v1/chat/completions endpoint ignores; it must never come back.
	if _, stillPresent := gotBody["think"]; stillPresent {
		t.Fatalf("expected `think` to be absent from payload, got %v", gotBody["think"])
	}
	if effort, ok := gotBody["reasoning_effort"].(string); !ok || effort != "none" {
		t.Fatalf("expected reasoning_effort:\"none\" in payload, got %v", gotBody["reasoning_effort"])
	}
	respFormat, ok := gotBody["response_format"].(map[string]any)
	if !ok || respFormat["type"] != "json_object" {
		t.Fatalf("expected response_format:{\"type\":\"json_object\"} in payload, got %v", gotBody["response_format"])
	}
	maxTokens, ok := gotBody["max_tokens"].(float64)
	if !ok || int(maxTokens) != defaultVLMMaxTokens {
		t.Fatalf("expected max_tokens:%d in payload, got %v", defaultVLMMaxTokens, gotBody["max_tokens"])
	}
	messages, ok := gotBody["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("expected system+user messages in payload, got %v", gotBody["messages"])
	}
	sysMsg, ok := messages[0].(map[string]any)
	if !ok {
		t.Fatalf("expected system message object, got %T", messages[0])
	}
	if sysPrompt, ok := sysMsg["content"].(string); !ok || !strings.Contains(sysPrompt, `"sodium_mg"`) {
		t.Fatalf("expected system prompt to request sodium_mg, got %v", sysMsg["content"])
	}
	userMsg, ok := messages[1].(map[string]any)
	if !ok {
		t.Fatalf("expected user message object, got %T", messages[1])
	}
	content, ok := userMsg["content"].([]any)
	if !ok || len(content) < 2 {
		t.Fatalf("expected multipart user content, got %v", userMsg["content"])
	}
	hasImagePart := false
	for _, partAny := range content {
		part, ok := partAny.(map[string]any)
		if !ok {
			continue
		}
		if part["type"] != "image_url" {
			continue
		}
		imgURL, ok := part["image_url"].(map[string]any)
		if !ok {
			continue
		}
		if url, ok := imgURL["url"].(string); ok && strings.HasPrefix(url, "data:image/") {
			hasImagePart = true
		}
	}
	if !hasImagePart {
		t.Fatalf("expected image_url content part with data URL, got %v", userMsg["content"])
	}
}

func TestVLMClient_ScanLabelSurfacesTimeoutError(t *testing.T) {
	smallJPG := makeTestJPEG(t, 32, 32)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"}}]}`))
	}))
	defer srv.Close()

	client := NewVLMClient(VLMConfig{BaseURL: srv.URL, Model: "qwen3-vl:8b", Timeout: 150 * time.Millisecond})
	preview, err := client.ScanLabel(context.Background(), smallJPG, nil)
	if err == nil {
		t.Fatalf("expected timeout error, got zero-value success %+v", preview)
	}
	if preview != nil {
		t.Fatalf("expected nil preview on timeout, got %+v", preview)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded in error chain, got %v", err)
	}
	var vlmErr *VLMError
	if !errors.As(err, &vlmErr) {
		t.Fatalf("expected *VLMError, got %T", err)
	}
}
