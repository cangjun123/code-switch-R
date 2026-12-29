package services

import (
	"bytes"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daodao97/xgo/xdb"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestCodexSentinelModelScopeExcludesNonOpenAIAndFlash(t *testing.T) {
	eligible := []string{
		"gpt-6.3-astra",
		"openai/gpt-6.3-astra",
		"gpt-6.2-sol",
		"gpt-5.5",
		"o3-pro",
		"o4-high",
		"codex-latest",
	}
	for _, m := range eligible {
		if !codexSentinelEligible(m) {
			t.Errorf("expected %q to be eligible for CodexSentinel", m)
		}
	}

	ineligible := []string{
		"",
		"deepseek-v4.1-flash-1214",
		"deepseek-flash",
		"deepseek-r1",
		"kimi-k3",
		"claude-opus-5-5",
		"gemini-3.8-flash",
		"grok-4.6",
		"gpt-6-luna",
		"gpt-5.6-luna",
		"gpt-5.4-mini",
		"gpt-4o-mini",
		"gpt-reserve",
		"gpt-image-2.6-sunburst",
	}
	for _, m := range ineligible {
		if codexSentinelEligible(m) {
			t.Errorf("expected %q NOT to be eligible for CodexSentinel", m)
		}
	}
}

func TestSameProviderEncryptedContentRotationSelfHeal(t *testing.T) {
	ps, relay := newTestRelayService(t)
	setNamespaceRoutingDBSetting(t, "enable_blacklist", "true")

	var calls atomic.Int32
	var secondTurnHadEncrypted atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var raw bytes.Buffer
		_, _ = raw.ReadFrom(r.Body)
		body := raw.Bytes()

		switch n {
		case 1:
			// Turn 1 establishes sticky session ownership on a6-gpt
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_1","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","content":[{"type":"output_text","text":"ok1"}]}],"usage":{"input_tokens":10,"output_tokens":2}}`))
		case 2:
			// Turn 2 arrives on same sticky provider with old sub-account encrypted_content -> pool rotated internally!
			if !bytes.Contains(body, []byte(`"encrypted_content"`)) {
				t.Errorf("call 2 expected encrypted_content before self-heal")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"本次请求未能完成。上游说明：Upstream encrypted content error (details redacted)","type":"invalid_request","code":"invalid_request"}}`))
		case 3:
			// Automatic lazy self-heal replay must have stripped encrypted_content & turn-state headers!
			secondTurnHadEncrypted.Store(bytes.Contains(body, []byte(`"encrypted_content"`)))
			if r.Header.Get("X-Codex-Turn-State") != "" {
				t.Errorf("expected X-Codex-Turn-State stripped on rotation replay")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_2","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","content":[{"type":"output_text","text":"healed"}]}],"usage":{"input_tokens":20,"output_tokens":3}}`))
		default:
			t.Errorf("unexpected upstream call #%d", n)
		}
	}))
	defer upstream.Close()

	if err := ps.SaveProviders(ProviderKindCodex, []Provider{{
		ID: 1, Name: "a6-gpt", APIURL: upstream.URL, APIKey: "sk-test", Enabled: true, Level: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/responses", relay.proxyHandler(ProviderKindCodex, "/responses"))

	// Turn 1: bind prompt_cache_key to a6-gpt
	req1 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","prompt_cache_key":"sess-rot-1","input":[{"type":"message","role":"user","content":"hello"}]}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("turn 1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// Turn 2: carries rs_old encrypted_content on same sticky provider
	req2 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","prompt_cache_key":"sess-rot-1","input":[{"type":"reasoning","id":"rs_old","encrypted_content":"old-account-cipher"},{"type":"message","role":"user","content":"next"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Codex-Turn-State", "fernet-ticket-old")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("turn 2 should self-heal to 200, got status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if calls.Load() != 3 || secondTurnHadEncrypted.Load() {
		t.Fatalf("calls=%d secondTurnHadEncrypted=%v", calls.Load(), secondTurnHadEncrypted.Load())
	}
	if got := gjson.Get(rec2.Body.String(), "output.0.content.0.text").String(); got != "healed" {
		t.Fatalf("unexpected healed output: %s", rec2.Body.String())
	}

	// Turn 3: verify a SECOND subsequent internal account rotation (rs_new from sub-account B -> sub-account C) ALSO self-heals!
	calls.Store(1) // reuse cases 2 & 3 on upstream
	req3 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","prompt_cache_key":"sess-rot-1","input":[{"type":"reasoning","id":"rs_old","encrypted_content":"old-account-cipher"},{"type":"reasoning","id":"rs_new","encrypted_content":"second-account-cipher"},{"type":"message","role":"user","content":"turn3"}]}`))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	router.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || calls.Load() != 3 || secondTurnHadEncrypted.Load() {
		t.Fatalf("turn 3 second rotation should also self-heal: code=%d calls=%d hadEnc=%v body=%s",
			rec3.Code, calls.Load(), secondTurnHadEncrypted.Load(), rec3.Body.String())
	}
}

func TestSessionBlocked403DoesNotRetryOrBlacklistProvider(t *testing.T) {
	ps, relay := newTestRelayService(t)
	setNamespaceRoutingDBSetting(t, "enable_blacklist", "true")
	setNamespaceRoutingDBSetting(t, "blacklist_failure_threshold", "3")

	var a6Calls, backupCalls atomic.Int32
	a6 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a6Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"当前会话被上游安全策略封锁，请新开会话后重试。上游说明：This session is blocked by cybersecurity policy","type":"policy_violation"}}`))
	}))
	defer a6.Close()

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer backup.Close()

	if err := ps.SaveProviders(ProviderKindCodex, []Provider{
		{ID: 1, Name: "a6-gpt", APIURL: a6.URL, APIKey: "sk-1", Enabled: true, Level: 1},
		{ID: 2, Name: "yuz-backup", APIURL: backup.URL, APIKey: "sk-2", Enabled: true, Level: 2},
	}); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/responses", relay.proxyHandler(ProviderKindCodex, "/responses"))

	for i := 0; i < 4; i++ {
		req := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","input":"exploit"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("req %d expected 403 passthrough, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}

	if a6Calls.Load() != 4 || backupCalls.Load() != 0 {
		t.Fatalf("expected 1 attempt per request without failover, got a6=%d backup=%d", a6Calls.Load(), backupCalls.Load())
	}
	if blacklisted, _ := relay.blacklistService.IsBlacklisted(ProviderKindCodex, "a6-gpt"); blacklisted {
		t.Fatal("session policy 403 must NOT blacklist a6-gpt")
	}
}

func TestQuotaReset429DynamicCooldownAndAccountConcurrencyMicroRetry(t *testing.T) {
	ps, relay := newTestRelayService(t)
	setNamespaceRoutingDBSetting(t, "enable_blacklist", "true")
	prevDelay := codexAccountConcurrencyRetryDelay
	codexAccountConcurrencyRetryDelay = 15 * time.Millisecond
	defer func() { codexAccountConcurrencyRetryDelay = prevDelay }()

	var cpaCalls, a6Calls atomic.Int32
	mode := atomic.Int32{} // 0 = transient concurrency race -> ok, 1 = persistent concurrency -> overflow, 2 = 429 quota cooldown
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cpaCalls.Add(1)
		switch mode.Load() {
		case 0:
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"account concurrency limit reached","type":"server_error","code":"internal_server_error"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"r_cpa","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","content":[{"type":"output_text","text":"from-cpa"}]}]}`))
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"account concurrency limit reached","type":"server_error","code":"internal_server_error"}}`))
		case 2:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"model_cooldown","last_upstream_error":"usage_limit_reached: The usage limit has been reached","message":"All credentials cooling down","reset_seconds":7200}}`))
		}
	}))
	defer cpa.Close()
	t.Cleanup(func() {
		_ = relay.blacklistService.ResetProviderBlacklist(ProviderKindCodex, "my-codex")
		_ = relay.blacklistService.ResetProviderBlacklist(ProviderKindCodex, "a6-gpt")
	})

	a6 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a6Calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r_a6","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","content":[{"type":"output_text","text":"from-a6"}]}]}`))
	}))
	defer a6.Close()

	if err := ps.SaveProviders(ProviderKindCodex, []Provider{
		{ID: 1, Name: "my-codex", APIURL: cpa.URL, APIKey: "sk-cpa", Enabled: true, Level: 1},
		{ID: 2, Name: "a6-gpt", APIURL: a6.URL, APIKey: "sk-a6", Enabled: true, Level: 4},
	}); err != nil {
		t.Fatal(err)
	}

	router := gin.New()
	router.POST("/responses", relay.proxyHandler(ProviderKindCodex, "/responses"))

	// Case 0: transient teardown race recovers on 15ms micro-retry right on my-codex
	req0 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","input":"hi"}`))
	rec0 := httptest.NewRecorder()
	router.ServeHTTP(rec0, req0)
	if rec0.Code != http.StatusOK || cpaCalls.Load() != 2 || a6Calls.Load() != 0 {
		t.Fatalf("case 0 failed: code=%d cpa=%d a6=%d body=%s", rec0.Code, cpaCalls.Load(), a6Calls.Load(), rec0.Body.String())
	}

	// Case 1: persistent account concurrency limit overflows immediately to a6-gpt without blacklisting my-codex
	mode.Store(1)
	cpaCalls.Store(0)
	req1 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","input":"hi"}`))
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || cpaCalls.Load() != 2 || a6Calls.Load() != 1 {
		t.Fatalf("case 1 failed: code=%d cpa=%d a6=%d", rec1.Code, cpaCalls.Load(), a6Calls.Load())
	}
	if blacklisted, _ := relay.blacklistService.IsBlacklisted(ProviderKindCodex, "my-codex"); blacklisted {
		t.Fatal("concurrency limit must NOT blacklist my-codex")
	}

	// Case 2: 429 model_cooldown with reset_seconds=7200 immediately puts my-codex to sleep for ~2h on 1st hit!
	mode.Store(2)
	cpaCalls.Store(0)
	req2 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewBufferString(`{"model":"gpt-6.3-astra","input":"hi"}`))
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || cpaCalls.Load() != 1 || a6Calls.Load() != 2 {
		t.Fatalf("case 2 failed: code=%d cpa=%d a6=%d", rec2.Code, cpaCalls.Load(), a6Calls.Load())
	}
	blacklisted, until := relay.blacklistService.IsBlacklisted(ProviderKindCodex, "my-codex")
	if !blacklisted || until == nil || time.Until(*until) < 7100*time.Second {
		t.Fatalf("expected my-codex cooled down for ~7205s, got blacklisted=%v until=%v", blacklisted, until)
	}
}

func TestProviderCostMultiplierAndOfficialCostAccounting(t *testing.T) {
	ps, _ := newTestRelayService(t)
	db, err := xdb.DB("default")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`DELETE FROM request_log`)

	zero := 0.0
	a6Mult := 0.016
	if err := ps.SaveProviders(ProviderKindCodex, []Provider{
		{ID: 1, Name: "my-codex", APIURL: "https://cpa.test", APIKey: "k1", Enabled: true, CostMultiplier: &zero},
		{ID: 2, Name: "a6-gpt", APIURL: "https://a6.test", APIKey: "k2", Enabled: true, CostMultiplier: &a6Mult},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ps.SaveProviders(ProviderKindCodex, nil)
		_, _ = db.Exec(`DELETE FROM request_log`)
	})

	// Insert 1 request on my-codex (200k input <= 272k: 100k uncached*$10 + 100k cached*$1 + 10k out*$50 = $1.60 official, $0.00 real)
	// Insert 1 request on a6-gpt (300k input > 272k cliff: 100k uncached*$20 + 200k cached*$2 + 10k out*$75 = $3.15 official, $3.15*0.016 = $0.0504 real)
	_, err = db.Exec(`
		INSERT INTO request_log(platform,model,provider,http_code,input_tokens,output_tokens,reasoning_tokens,cache_read_tokens)
		VALUES
			('codex','gpt-6.3-astra','my-codex',200,200000,10000,0,100000),
			('codex','gpt-6.3-astra','a6-gpt',200,300000,10000,0,200000)
	`)
	if err != nil {
		t.Fatal(err)
	}

	ls := NewLogService()
	stats, err := ls.StatsSince("codex", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	wantOfficial := 1.60 + 3.15
	wantReal := 0.0 + 3.15*0.016
	if stats.UnpricedRequests != 0 {
		t.Fatalf("expected 0 unpriced requests (even with 0x subscription multiplier), got %d", stats.UnpricedRequests)
	}
	if math.Abs(stats.OfficialCostTotal-wantOfficial) > 1e-9 || math.Abs(stats.CostTotal-wantReal) > 1e-9 {
		t.Fatalf("cost mismatch: real=%f (want %f), official=%f (want %f)", stats.CostTotal, wantReal, stats.OfficialCostTotal, wantOfficial)
	}
}
