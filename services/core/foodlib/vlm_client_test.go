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
		`{"name":"HEB Mushroom Pizza","brand":"H-E-B","serving_description":"1 pizza (450g)","serving_weight_g":450,"carbs_g":120,"sugar_g":6,"fiber_g":5,"fat_g":32,"saturated_fat_g":14.5,"protein_g":40,"ingredients_text":"Wheat flour, mozzarella cheese, mushrooms","gi_tier":"fast","gi_rationale":"Refined wheat crust.","is_liquid_rescue":false,"confidence":0.92}`,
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

	// 2) Fenced JSON + macro bounds sanitization (sugar<=carbs, fiber<=carbs, fat>=0, confidence<=1, omitted saturated_fat_g=nil).
	preview2, err := client.ScanLabel(context.Background(), smallJPG, smallJPG)
	if err != nil {
		t.Fatalf("ScanLabel #2 failed: %v", err)
	}
	if preview2.FatG != 0 || preview2.SugarG != 20 || preview2.FiberG != 20 || preview2.Confidence != 1 || preview2.SaturatedFatG != nil {
		t.Fatalf("expected sanitized bounds, got %+v", preview2)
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
