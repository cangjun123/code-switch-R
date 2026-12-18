package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/daodao97/xgo/xdb"
)

func TestCodexSilentModelDowngrade(t *testing.T) {
	for _, tc := range []struct {
		request, response, limit string
		want                     bool
	}{
		{"", "gpt-6-luna", "luna_reserve", false},
		{"openai/GPT-6.3-ASTRA", "gateway/gpt-6-luna", "", true},
		{"gpt-6.3-astra", "gpt-5.6-sol", "", true},
		{"gpt-6.3-astra", "gpt-4o-mini", "", true},
		{"gpt-6.3-astra", "openai/gpt-6.3-astra-2026-10-01", "", false},
		{"gpt-6.3-astra", "", "", false},
		{"gpt-6.1-sol", "gpt-6-terra", "", true},
		{"gpt-6.1-sol", "gpt-6.3-astra", "", false},
		{"gpt-6.1-sol", "gpt-6.2-sol", "", false},
		{"gpt-6-terra", "gpt-6-luna", "", true},
		{"gpt-6-terra", "mini", "", true},
		{"gpt-6-terra", "gpt-5.6-sol", "", false},
		{"luna/openai/GPT-5.5", "gpt-4o-MINI", "", true},
		{"gpt-5.5", "gpt-6-luna", "", true},
		{"gpt-4o-mini", "gpt-6-luna", "", false},
		{"gpt-6-luna", "gpt-4o-mini", "LUNA_RESERVE", false},
		{"gpt-reserve", "", "gpt-reserve", false},
		{"gpt-5.5", "", "GPT-RESERVE", true},
		{"gpt-6-sol", "gpt-6-sol", "Luna_Reserve", true},
		{"other", "gpt-4o-mini", "standard", false},
	} {
		if got := isCodexSilentModelDowngrade(tc.request, tc.response, tc.limit); got != tc.want {
			t.Errorf("request=%q response=%q limit=%q: got %t, want %t", tc.request, tc.response, tc.limit, got, tc.want)
		}
	}
}

func TestCodexPreflightSubstitutionClosesBody(t *testing.T) {
	for _, payload := range []string{
		`{"rate_limits":{"limit_name":"gpt-reserve"}}`,
		`{"response":{"rate_limits":{"limit_name":"gpt-reserve"}}}`,
		`{"rate_limits":[{"limit_name":"standard"},{"limit_name":"gpt-reserve"}]}`,
		`{"rate_limits":{"limit_name":"standard"},"response":{"rate_limits":[{},{"limit_name":"gpt-reserve"}]}}`,
	} {
		body := &closeTrackingResponseBody{Reader: strings.NewReader("data: " + payload + "\n\n")}
		resp := newCodexPreflightTestResponse(201, "text/event-stream", body)
		err := codexResponsePreflightFailure(context.Background(), resp, true, "provider", "gpt-6-sol")
		var sub *codexModelSubstitutedError
		if !errors.As(err, &sub) || sub.RequestedModel != "gpt-6-sol" || sub.ResponseModel != "" ||
			sub.LimitName != "gpt-reserve" || sub.StatusCode != 201 || !body.closed {
			t.Errorf("%s: err=%+v closed=%t", payload, err, body.closed)
		}
	}
}

func TestCodexModelPreflightStopsAtOutput(t *testing.T) {
	body := "data: " + `{"type":"response.output_text.delta","delta":"ok"}` + "\n\ndata: " + `{"model":"gpt-6-luna"}` + "\n\n"
	resp := newCodexStreamResponse([]byte(body))
	if err := codexResponsePreflightFailure(context.Background(), resp, true, "provider", "gpt-6.3-astra"); err != nil {
		t.Fatal(err)
	}
	defer resp.RawResponse.Body.Close()
	if got, err := io.ReadAll(resp.RawResponse.Body); err != nil || string(got) != body {
		t.Fatalf("replayed=%q err=%v", got, err)
	}
}

func TestCodexFixedModeImmediateFailover(t *testing.T) {
	const snapshot = "gpt-6.3-astra-2026-10-01"
	for _, tc := range []struct {
		name                       string
		stream, buffered           bool
		status                     int
		body, responseModel, limit string
	}{
		{"sse-model", true, false, 200, "data: " + `{"type":"response.created","response":{"model":"gpt-5.6-luna"},"model":"gpt-6.3-astra"}` + "\n\n", "gpt-5.6-luna", ""},
		{"json-model", false, true, 200, `{"model":"gpt-5.6-luna","status":"completed"}`, "gpt-5.6-luna", ""},
		{"sse-pool", true, true, 200, "data: " + `{"type":"response.created","response":{"model":"gpt-6.3-astra"}}` + "\n\ndata: " + `{"type":"response.in_progress","response":{"rate_limits":[{"limit_name":"standard"},{"limit_name":"luna_reserve"}]}}` + "\n\n", "gpt-6.3-astra", "luna_reserve"},
		{"json-pool", false, false, 200, `{"model":"gpt-6.3-astra","rate_limits":{"limit_name":"luna_reserve"}}`, "gpt-6.3-astra", "luna_reserve"},
		{"overload", true, true, 200, codexCapacitySSE("server_is_overloaded", "busy"), "", ""},
		{"429", false, false, 429, `{"error":"too many requests to decode encrypted content"}`, "", ""},
		{"429-empty", false, true, 429, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			providers, relay := newTestRelayService(t)
			if GlobalDBQueueLogs == nil {
				if err := InitGlobalDBQueue(); err != nil {
					t.Fatal(err)
				}
			}
			setNamespaceRoutingDBSetting(t, "enable_blacklist", "true")
			setNamespaceRoutingDBSetting(t, "blacklist_level_enabled", "false")
			setNamespaceRoutingDBSetting(t, "blacklist_failure_threshold", "3")
			setNamespaceRoutingRetryWait(t, relay.blacklistService.settingsService, 0)
			setCapacityTestDegradation(t, relay, tc.buffered)
			if !relay.blacklistService.ShouldUseFixedMode() || shouldDetectCodexDegradation(relay.appSettings, ProviderKindCodex, "/responses") != tc.buffered {
				t.Fatal("unexpected retry settings")
			}
			name := "preflight-" + tc.name
			clearNamespaceRoutingBlacklistRows(t, name, name+"-fallback")
			contentType := "application/json"
			okBody := `{"status":"completed","model":"` + snapshot + `","output":[{"type":"message","text":"ok"}]}`
			if tc.stream {
				contentType = "text/event-stream"
				okBody = "data: " + `{"type":"response.created","response":{"model":"` + snapshot + `"}}` + "\n\n" + string(codexSSE(32))
			}
			var first, second atomic.Int32
			bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				first.Add(1)
				w.Header().Set("X-Rejected-Provider", "leaked")
				w.Header().Set("Content-Type", contentType)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer bad.Close()
			good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				second.Add(1)
				w.Header().Set("Content-Type", contentType)
				_, _ = io.WriteString(w, okBody)
			}))
			defer good.Close()
			if err := providers.SaveProviders(ProviderKindCodex, []Provider{
				{ID: 1, Name: name, APIURL: bad.URL, APIKey: "a", Enabled: true, Level: 1, ModelMapping: map[string]string{"alias": "gpt-6.3-astra"}},
				{ID: 2, Name: name + "-fallback", APIURL: good.URL, APIKey: "b", Enabled: true, Level: 2, ModelMapping: map[string]string{"alias": "gpt-6.3-astra"}},
			}); err != nil {
				t.Fatal(err)
			}
			rec := performCodexNamespaceTestRequest(t, relay, []byte(fmt.Sprintf(`{"model":"alias","stream":%t,"prompt_cache_key":"preflight","input":[{"type":"reasoning","id":"rs_id","encrypted_content":"foreign"},{"type":"message","role":"user","content":"hi"}]}`, tc.stream)))
			if rec.Code != 200 || rec.Body.String() != okBody || rec.Header().Get("X-Rejected-Provider") != "" {
				t.Fatalf("unexpected client response %d %v %q", rec.Code, rec.Header(), rec.Body.String())
			}
			if first.Load() != 1 || second.Load() != 1 || blacklistFailureCount(t, relay, ProviderKindCodex, name) != 1 {
				t.Fatalf("calls=%d/%d, expected one failure followed by one success", first.Load(), second.Load())
			}
			db, err := xdb.DB("default")
			if err != nil {
				t.Fatal(err)
			}
			var degraded, code, resend int
			var model, message string
			err = db.QueryRow(`SELECT is_degraded, http_code, response_model, error_message, resend_count FROM request_log WHERE provider=? ORDER BY id DESC LIMIT 1`, name).Scan(&degraded, &code, &model, &message, &resend)
			if err != nil || code != tc.status || resend != 0 || degraded != boolToInt(tc.responseModel != "") || model != tc.responseModel {
				t.Fatalf("log: degraded=%d status=%d model=%s resend=%d message=%s err=%v", degraded, code, model, resend, message, err)
			}
			if degraded == 1 && (!strings.Contains(message, "gpt-6.3-astra") || !strings.Contains(message, tc.limit) || !strings.Contains(message, "substituted")) {
				t.Errorf("missing substitution details: %s", message)
			}
		})
	}
}

func TestSkipProviderRetryRequiresTypedUpstreamError(t *testing.T) {
	for _, err := range []error{errors.New("upstream status 429"), &upstreamHTTPStatusError{status: 500}, &upstreamHTTPStatusError{status: 502}, &upstreamHTTPStatusError{status: 503, message: "429"}, io.ErrUnexpectedEOF} {
		if shouldSkipProviderRetry(err) {
			t.Errorf("should retry %v", err)
		}
	}
}
