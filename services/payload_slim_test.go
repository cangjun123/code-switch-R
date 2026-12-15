package services

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func makeNoisyPNGDataURI(w, h int, transparent bool) string {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	// Pseudo-random gradient + UI grid lines so PNG doesn't trivially collapse to 2 KB
	var seed uint32 = 0x12345678
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seed = seed*1664525 + 1013904223
			a := uint8(255)
			if transparent && x < 10 && y < 10 {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x + int(seed>>24)) & 0xff),
				G: uint8((y + int(seed>>16)) & 0xff),
				B: uint8(((x ^ y) + int(seed>>8)) & 0xff),
				A: a,
			})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func makeLargeJPEGDataURI(w, h int) string {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var seed uint32 = 0xabcdef01
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			seed = seed*1664525 + 1013904223
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*3 + int(seed>>26)) & 0xff),
				G: uint8((y*3 + int(seed>>18)) & 0xff),
				B: uint8(((x+y)*2 + int(seed>>10)) & 0xff),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 98})
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestSlimRequestInlineImagesAndCache(t *testing.T) {
	histPhoto := makeLargeJPEGDataURI(3200, 2400)
	currScreen := makeNoisyPNGDataURI(1600, 1000, false)
	transIcon := makeNoisyPNGDataURI(900, 900, true)

	payloadObj := map[string]any{
		"model": "gpt-6.3-astra",
		"input": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_image", "image_url": histPhoto},
					map[string]any{"type": "input_text", "text": `code literal: "data:image/png;base64,iVBORw0KGgo="`},
				},
			},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "output_text", "text": "seen first image"},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_image", "image_url": currScreen},
					map[string]any{"type": "input_image", "image_url": transIcon},
				},
			},
		},
	}

	rawJSON, err := json.Marshal(payloadObj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	slimmed, stats := slimRequestInlineImages(rawJSON)
	if stats.TotalFound != 3 {
		t.Fatalf("TotalFound=%d, want 3", stats.TotalFound)
	}
	if stats.CompressedCount != 2 {
		t.Fatalf("CompressedCount=%d, want 2 (transparent PNG must remain untouched)", stats.CompressedCount)
	}
	if len(slimmed) >= len(rawJSON)*65/100 {
		t.Fatalf("expected significant reduction: raw=%d slimmed=%d", len(rawJSON), len(slimmed))
	}

	// Ensure valid JSON and verify resolutions & transparent preservation
	var parsed map[string]any
	if err := json.Unmarshal(slimmed, &parsed); err != nil {
		t.Fatalf("unmarshal slimmed JSON: %v", err)
	}
	inputs := parsed["input"].([]any)
	u0 := inputs[0].(map[string]any)["content"].([]any)[0].(map[string]any)["image_url"].(string)
	if !strings.HasPrefix(u0, "data:image/jpeg;base64,") {
		t.Fatalf("expected historical photo transcoded to jpeg")
	}
	raw0, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(u0, "data:image/jpeg;base64,"))
	cfg0, err := jpeg.DecodeConfig(bytes.NewReader(raw0))
	if err != nil || cfg0.Width != 2048 || cfg0.Height != 1536 {
		t.Fatalf("expected 2048x1536 downscale, got %+v err=%v", cfg0, err)
	}

	// Transparent PNG in user turn 2 must remain exact original PNG
	u2Trans := inputs[2].(map[string]any)["content"].([]any)[1].(map[string]any)["image_url"].(string)
	if u2Trans != transIcon {
		t.Fatalf("transparent PNG was modified!")
	}

	// Second call must hit bounded SHA-256 cache for BOTH the 2 compressed images AND the 1 skipped transparent PNG!
	_, stats2 := slimRequestInlineImages(rawJSON)
	if stats2.CacheHits != 3 {
		t.Fatalf("CacheHits=%d, want 3 (2 compressed + 1 negative-cached skip)", stats2.CacheHits)
	}
}

func TestReadHTTPRequestBodyPreallocatesExactSize(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 2*1024*1024+123)
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1/responses", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	got, err := readHTTPRequestBody(req)
	if err != nil {
		t.Fatalf("readHTTPRequestBody: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("length mismatch: got %d, want %d", len(got), len(payload))
	}
	if cap(got) > len(payload)+bytes.MinRead*2 {
		t.Fatalf("unexpected buffer doubling: len=%d cap=%d", len(got), cap(got))
	}
}

func TestMaybeGzipUpstreamBody(t *testing.T) {
	largeJSON := []byte(strings.Repeat(`{"role":"user","content":"hello world from codeswitch relay test"},`, 600))
	gz, ok := maybeGzipUpstreamBody(largeJSON)
	if !ok {
		t.Fatalf("expected gzip compression to trigger")
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	roundtrip, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(roundtrip, largeJSON) {
		t.Fatalf("roundtrip mismatch: err=%v", err)
	}
}

func TestPostCodexResponsesRequestGzipAndFallback(t *testing.T) {
	var gotEncoding string
	var gotBody []byte
	srv := newLocalHTTPTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotEncoding = r.Header.Get("Content-Encoding")
		raw, _ := io.ReadAll(r.Body)
		if gotEncoding == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				t.Errorf("bad gzip stream: %v", err)
			} else {
				gotBody, _ = io.ReadAll(zr)
				_ = zr.Close()
			}
		} else {
			gotBody = raw
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"id":"resp_1","status":"completed"}`))
	})
	defer srv.Close()

	relay := &ProviderRelayService{httpClient: srv.Client()}
	bigPayload := []byte(`{"model":"gpt-6.3-astra","input":"` + strings.Repeat("compressible_codex_context_", 1200) + `"}`)
	ctx := withUpstreamRequestGzip(t.Context())
	resp, err := relay.postCodexResponsesRequest(ctx, srv.URL+"/v1/responses", nil, map[string]string{"Content-Type": "application/json"}, bigPayload, "my-codex")
	if err != nil {
		t.Fatalf("postCodexResponsesRequest: %v", err)
	}
	_ = resp.RawResponse.Body.Close()
	if gotEncoding != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", gotEncoding)
	}
	if !bytes.Equal(gotBody, bigPayload) {
		t.Fatalf("decompressed payload mismatch: got %d bytes, want %d bytes", len(gotBody), len(bigPayload))
	}
}

func newLocalHTTPTestServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	return httptest.NewServer(h)
}
