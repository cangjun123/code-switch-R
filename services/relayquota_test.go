package services

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/daodao97/xgo/xdb"
	"github.com/tidwall/gjson"
)

func TestRelayQuotaWindowUsesServerLocalCalendar(t *testing.T) {
	loc := time.FixedZone("CST", 8*60*60)
	cases := []struct {
		period    string
		current   time.Time
		wantStart string
		wantNext  string
	}{
		{RelayQuotaPeriodDaily, time.Date(2026, 8, 31, 18, 20, 0, 0, loc), "2026-08-31T00:00:00+08:00", "2026-09-01T00:00:00+08:00"},
		{RelayQuotaPeriodWeekly, time.Date(2026, 9, 2, 18, 20, 0, 0, loc), "2026-08-31T00:00:00+08:00", "2026-09-07T00:00:00+08:00"},
		{RelayQuotaPeriodMonthly, time.Date(2026, 8, 31, 18, 20, 0, 0, loc), "2026-08-01T00:00:00+08:00", "2026-09-01T00:00:00+08:00"},
	}
	for _, tc := range cases {
		start, next := relayQuotaWindow(tc.current, tc.period)
		if start.Format(time.RFC3339) != tc.wantStart || next.Format(time.RFC3339) != tc.wantNext {
			t.Fatalf("period %s: got %s -> %s", tc.period, start.Format(time.RFC3339), next.Format(time.RFC3339))
		}
	}
	start, next := relayQuotaWindow(time.Date(2026, 8, 31, 18, 20, 0, 0, loc), RelayQuotaPeriodOnce)
	if !next.IsZero() || start.Hour() != 18 {
		t.Fatalf("once period should not have a reset: start=%v next=%v", start, next)
	}
}

func TestRelayQuotaCostBreakdownAndSubsets(t *testing.T) {
	price := &relayModelPriceRecord{
		InputNano:       1_000_000_000,
		CachedInputNano: 100_000_000,
		OutputNano:      2_000_000_000,
		ReasoningNano:   4_000_000_000,
	}
	amount, priced, err := calculateRelayCostNanoUSD(RelayQuotaUsage{
		InputTokens:           1_000_000,
		CachedInputTokens:     200_000,
		OutputTokens:          500_000,
		ReasoningOutputTokens: 100_000,
	}, price)
	if err != nil {
		t.Fatalf("calculate cost: %v", err)
	}
	// 0.8M * $1 + 0.2M * $0.1 + 0.4M * $2 + 0.1M * $4 = $2.02
	if amount != 2_020_000_000 || !priced {
		t.Fatalf("amount=%d priced=%v, want 2020000000/true", amount, priced)
	}
	freeAmount, freePriced, err := calculateRelayCostNanoUSD(RelayQuotaUsage{InputTokens: 10}, &relayModelPriceRecord{})
	if err != nil || freeAmount != 0 || !freePriced {
		t.Fatalf("zero configured price should be free but priced: amount=%d priced=%v err=%v", freeAmount, freePriced, err)
	}
	unknownAmount, unknownPriced, err := calculateRelayCostNanoUSD(RelayQuotaUsage{InputTokens: 10}, nil)
	if err != nil || unknownAmount != 0 || unknownPriced {
		t.Fatalf("unknown price should be unpriced/free: amount=%d priced=%v err=%v", unknownAmount, unknownPriced, err)
	}
}

func TestEnsureChatCompletionUsageOptionPreservesOptions(t *testing.T) {
	body := []byte(`{"model":"m","stream":true,"stream_options":{"foo":"bar"}}`)
	updated := ensureChatCompletionUsageOption(body)
	if got := string(updated); got == string(body) {
		t.Fatal("expected stream_options to be added")
	}
	if !gjson.GetBytes(updated, "stream_options.include_usage").Bool() || gjson.GetBytes(updated, "stream_options.foo").String() != "bar" {
		t.Fatalf("stream options not preserved: %s", updated)
	}
	nonStream := []byte(`{"model":"m","stream":false}`)
	if string(ensureChatCompletionUsageOption(nonStream)) != string(nonStream) {
		t.Fatal("non-stream request should remain unchanged")
	}
}

func TestCodexUsageParserKeepsFinalCumulativeSSEUsage(t *testing.T) {
	var usage ReqeustLog
	parseEventPayload("data: {\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":2}}}\n\n"+
		"data: {\"response\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":5,\"input_tokens_details\":{\"cached_tokens\":3},\"output_tokens_details\":{\"reasoning_tokens\":2}}}}\n", CodexParseTokenUsageFromResponse, &usage)
	if usage.InputTokens != 20 || usage.OutputTokens != 5 || usage.CacheReadTokens != 3 || usage.ReasoningTokens != 2 {
		t.Fatalf("unexpected cumulative usage: %+v", usage)
	}
}

func TestCodexUsageParserAcceptsTopLevelUsageAliases(t *testing.T) {
	var usage ReqeustLog
	CodexParseTokenUsageFromResponse(`{"usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":3,"reasoning_tokens":2}}`, &usage)
	if usage.InputTokens != 10 || usage.OutputTokens != 4 || usage.CacheReadTokens != 3 || usage.ReasoningTokens != 2 {
		t.Fatalf("unexpected aliased usage: %+v", usage)
	}
}

func TestRequestLogHookParsesNonStreamingCodexJSON(t *testing.T) {
	var usage ReqeustLog
	ReqeustLogHook(nil, ProviderKindCodex, &usage)([]byte(`{"usage":{"input_tokens":7,"output_tokens":3,"input_tokens_details":{"cached_tokens":2}}}`))
	if usage.InputTokens != 7 || usage.OutputTokens != 3 || usage.CacheReadTokens != 2 {
		t.Fatalf("non-stream usage was not parsed: %+v", usage)
	}
}

func TestRelayQuotaRoundTripAndIdempotency(t *testing.T) {
	db, err := xdb.DB("default")
	if err != nil {
		t.Setenv("HOME", t.TempDir())
		if initErr := InitDatabase(); initErr != nil {
			t.Skipf("database is not initialized: %v", initErr)
		}
		db, err = xdb.DB("default")
		if err != nil {
			t.Fatalf("database after initialization: %v", err)
		}
	}
	key := &CodexRelayKey{ID: "quota-test-" + time.Now().Format("150405.000000000"), TokenLimit: 100, USDLimit: "1", QuotaPeriod: RelayQuotaPeriodOnce}
	quota := NewRelayQuotaService()
	if err := ensureRelayQuotaTables(); err != nil {
		t.Fatalf("ensure quota tables: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM relay_key_quota_state WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_key_quota_settlement WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_model_price WHERE model = ?", "quota-test-model")
	}()
	if _, err := quota.UpsertModelPrice(RelayModelPrice{Model: "quota-test-model", Input: "1", CachedInput: "0.1", Output: "2", ReasoningOutput: "4"}); err != nil {
		t.Fatalf("upsert price: %v", err)
	}
	decision, err := quota.Check(key)
	if err != nil || !decision.Allowed {
		t.Fatalf("initial check: allowed=%v err=%v", decision.Allowed, err)
	}
	usage := RelayQuotaUsage{InputTokens: 80, CachedInputTokens: 10, OutputTokens: 20, ReasoningOutputTokens: 5}
	first, err := quota.Settle(key, "quota-attempt-1", "provider", "quota-test-model", usage)
	if err != nil || first.AlreadySet || first.Amount == "0" {
		t.Fatalf("first settlement: %+v err=%v", first, err)
	}
	second, err := quota.Settle(key, "quota-attempt-1", "provider", "quota-test-model", usage)
	if err != nil || !second.AlreadySet {
		t.Fatalf("duplicate settlement: %+v err=%v", second, err)
	}
	status, err := quota.Status(key)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.TokenUsed != 100 || !status.TokenExhausted || status.USDUsed == "0" {
		t.Fatalf("unexpected status: %+v", status)
	}
	decision, err = quota.Check(key)
	if err != nil || decision.Allowed || decision.Reason != "token" {
		t.Fatalf("exhausted check: %+v err=%v", decision, err)
	}
}

func TestRelayQuotaUnpricedModelsResolveAfterPriceConfiguration(t *testing.T) {
	if _, err := xdb.DB("default"); err != nil {
		t.Setenv("HOME", t.TempDir())
		if initErr := InitDatabase(); initErr != nil {
			t.Skipf("database is not initialized: %v", initErr)
		}
	}
	quota := NewRelayQuotaService()
	key := &CodexRelayKey{ID: "unpriced-test-" + time.Now().Format("150405.000000000"), QuotaPeriod: RelayQuotaPeriodOnce}
	defer func() {
		db, _ := xdb.DB("default")
		_, _ = db.Exec("DELETE FROM relay_key_quota_settlement WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_unpriced_model_seen WHERE model = ?", "unpriced-test-model")
		_, _ = db.Exec("DELETE FROM relay_model_price WHERE model = ?", "unpriced-test-model")
	}()
	if _, err := quota.Settle(key, "unpriced-attempt", "p", "unpriced-test-model", RelayQuotaUsage{InputTokens: 1}); err != nil {
		t.Fatalf("settle unknown: %v", err)
	}
	models, err := quota.ListUnpricedModels()
	if err != nil || !relayQuotaTestContainsUnpricedModel(models, "unpriced-test-model") {
		t.Fatalf("expected unpriced model, models=%v err=%v", models, err)
	}
	if _, err := quota.UpsertModelPrice(RelayModelPrice{Model: "unpriced-test-model", Input: "0", CachedInput: "0", Output: "0", ReasoningOutput: "0"}); err != nil {
		t.Fatalf("configure free price: %v", err)
	}
	models, err = quota.ListUnpricedModels()
	if err != nil || relayQuotaTestContainsUnpricedModel(models, "unpriced-test-model") {
		t.Fatalf("configured free model should resolve warning, models=%v err=%v", models, err)
	}
}

func TestRelayQuotaBuiltinPricesCanBeOverriddenAndRestored(t *testing.T) {
	db, err := xdb.DB("default")
	if err != nil {
		t.Setenv("HOME", t.TempDir())
		if initErr := InitDatabase(); initErr != nil {
			t.Skipf("database is not initialized: %v", initErr)
		}
		db, err = xdb.DB("default")
		if err != nil {
			t.Fatalf("database after initialization: %v", err)
		}
	}
	const model = "gpt-5.6-luna"
	if _, err := db.Exec("DELETE FROM relay_model_price WHERE model = ?", model); err != nil {
		t.Fatalf("clear model override: %v", err)
	}
	if _, err := db.Exec("DELETE FROM relay_deleted_model_price WHERE model = ?", model); err != nil {
		t.Fatalf("clear deleted model: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM relay_model_price WHERE model = ?", model)
		_, _ = db.Exec("DELETE FROM relay_deleted_model_price WHERE model = ?", model)
	}()

	quota := NewRelayQuotaService()
	prices, err := quota.ListModelPrices()
	if err != nil {
		t.Fatalf("list built-in prices: %v", err)
	}
	if len(prices) != 14 {
		t.Fatalf("expected exactly 14 curated OpenAI price list entries, got %d entries: %+v", len(prices), prices)
	}
	builtin := relayQuotaTestFindPrice(prices, model)
	if builtin == nil || builtin.Source != "builtin" || builtin.Input != "1" || builtin.CachedInput != "0.1" || builtin.Output != "6" || builtin.ReasoningOutput != "6" {
		t.Fatalf("unexpected built-in price: %+v", builtin)
	}
	for _, expectedModel := range []string{"gpt-5.5", "gpt-5.6-luna", "gpt-5.6-terra", "gpt-5.6-sol", "gpt-6-astra"} {
		if relayQuotaTestFindPrice(prices, expectedModel) == nil {
			t.Fatalf("expected curated model %s was not listed", expectedModel)
		}
	}
	if relayQuotaTestFindPrice(prices, "gpt-4") != nil || relayQuotaTestFindPrice(prices, "gpt-5.3-codex") != nil {
		t.Fatal("unselected models were unexpectedly listed in built-in prices")
	}
	now := time.Now().Unix()
	if _, err := db.Exec(`
		INSERT INTO relay_unpriced_model_seen(model, first_seen_at, last_seen_at, call_count)
		VALUES (?, ?, ?, 1)
		ON CONFLICT(model) DO UPDATE SET last_seen_at = excluded.last_seen_at
	`, model, now, now); err != nil {
		t.Fatalf("seed stale unpriced warning: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM relay_unpriced_model_seen WHERE model = ?", model) }()
	unpriced, err := quota.ListUnpricedModels()
	if err != nil {
		t.Fatalf("list unpriced models: %v", err)
	}
	if relayQuotaTestContainsUnpricedModel(unpriced, model) {
		t.Fatalf("built-in model remained in unpriced warning: %+v", unpriced)
	}

	record, priced, err := quota.lookupModelPrice(model)
	if err != nil || !priced || record.InputNano != 1_000_000_000 || record.OutputNano != 6_000_000_000 {
		t.Fatalf("lookup built-in price: record=%+v priced=%v err=%v", record, priced, err)
	}
	custom, err := quota.UpsertModelPrice(RelayModelPrice{
		Model: model, Input: "9", CachedInput: "0.9", Output: "18", ReasoningOutput: "19",
	})
	if err != nil {
		t.Fatalf("override built-in price: %v", err)
	}
	if custom.Source != "custom" || !custom.CanRestore {
		t.Fatalf("unexpected override metadata: %+v", custom)
	}
	record, priced, err = quota.lookupModelPrice(model)
	if err != nil || !priced || record.InputNano != 9_000_000_000 || record.ReasoningNano != 19_000_000_000 {
		t.Fatalf("custom override did not win: record=%+v priced=%v err=%v", record, priced, err)
	}
	if err := quota.RestoreModelPrice(model); err != nil {
		t.Fatalf("restore model override: %v", err)
	}
	record, priced, err = quota.lookupModelPrice(model)
	if err != nil || !priced || record.InputNano != 1_000_000_000 {
		t.Fatalf("built-in price was not restored: record=%+v priced=%v err=%v", record, priced, err)
	}

	// Now test deleting the model entirely (even though it's built-in)
	if err := quota.DeleteModelPrice(model); err != nil {
		t.Fatalf("delete built-in model price: %v", err)
	}
	record, priced, err = quota.lookupModelPrice(model)
	if err != nil || priced {
		t.Fatalf("deleted built-in model should not be priced: record=%+v priced=%v err=%v", record, priced, err)
	}
	pricesAfterDelete, err := quota.ListModelPrices()
	if err != nil {
		t.Fatalf("list prices after delete: %v", err)
	}
	if relayQuotaTestFindPrice(pricesAfterDelete, model) != nil {
		t.Fatalf("deleted built-in model %s still appeared in ListModelPrices", model)
	}
}

func relayQuotaTestFindPrice(prices []RelayModelPrice, model string) *RelayModelPrice {
	for i := range prices {
		if prices[i].Model == model {
			return &prices[i]
		}
	}
	return nil
}

func relayQuotaTestContainsUnpricedModel(models []RelayUnpricedModel, target string) bool {
	for _, model := range models {
		if model.Model == target {
			return true
		}
	}
	return false
}

func TestRelayQuotaPeriodRollsAtBoundary(t *testing.T) {
	if _, err := xdb.DB("default"); err != nil {
		t.Setenv("HOME", t.TempDir())
		if initErr := InitDatabase(); initErr != nil {
			t.Skipf("database is not initialized: %v", initErr)
		}
	}
	loc := time.FixedZone("CST", 8*60*60)
	current := time.Date(2026, 8, 31, 23, 59, 59, 0, loc)
	quota := NewRelayQuotaService()
	quota.SetClockForTest(func() time.Time { return current }, func() *time.Location { return loc })
	key := &CodexRelayKey{ID: "boundary-test-" + time.Now().Format("150405.000000000"), TokenLimit: 10, QuotaPeriod: RelayQuotaPeriodDaily}
	defer func() {
		db, _ := xdb.DB("default")
		_, _ = db.Exec("DELETE FROM relay_key_quota_state WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_key_quota_settlement WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_unpriced_model_seen WHERE model = ?", "unknown-boundary-model")
	}()
	if _, err := quota.Settle(key, "boundary-attempt", "p", "unknown-boundary-model", RelayQuotaUsage{InputTokens: 5}); err != nil {
		t.Fatalf("settle before boundary: %v", err)
	}
	current = time.Date(2026, 9, 1, 0, 0, 1, 0, loc)
	status, err := quota.Status(key)
	if err != nil {
		t.Fatalf("status after boundary: %v", err)
	}
	if status.TokenUsed != 0 || status.WindowStartedAt != "2026-09-01T00:00:00+08:00" {
		t.Fatalf("quota did not roll over: %+v", status)
	}
}

func TestRelayQuotaManualResetUsesCalendarWindow(t *testing.T) {
	if _, err := xdb.DB("default"); err != nil {
		t.Setenv("HOME", t.TempDir())
		if initErr := InitDatabase(); initErr != nil {
			t.Skipf("database is not initialized: %v", initErr)
		}
	}
	loc := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 8, 19, 15, 42, 0, 0, loc)
	quota := NewRelayQuotaService()
	quota.SetClockForTest(func() time.Time { return now }, func() *time.Location { return loc })
	key := &CodexRelayKey{ID: "manual-reset-" + now.Format("150405.000000000"), TokenLimit: 100, QuotaPeriod: RelayQuotaPeriodWeekly}
	defer func() {
		db, _ := xdb.DB("default")
		_, _ = db.Exec("DELETE FROM relay_key_quota_state WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_key_quota_settlement WHERE relay_key_id = ?", key.ID)
		_, _ = db.Exec("DELETE FROM relay_unpriced_model_seen WHERE model = ?", "unknown-manual-reset-model")
	}()
	if _, err := quota.Settle(key, "manual-reset-attempt", "p", "unknown-manual-reset-model", RelayQuotaUsage{InputTokens: 3}); err != nil {
		t.Fatalf("settle before reset: %v", err)
	}
	if err := quota.Reset(key); err != nil {
		t.Fatalf("reset: %v", err)
	}
	status, err := quota.Status(key)
	if err != nil {
		t.Fatalf("status after reset: %v", err)
	}
	if status.TokenUsed != 0 || status.WindowStartedAt != "2026-08-17T00:00:00+08:00" {
		t.Fatalf("manual reset did not retain calendar window: %+v", status)
	}
}

func TestRelayQuotaStatusDoesNotStartTracking(t *testing.T) {
	if _, err := xdb.DB("default"); err != nil {
		t.Setenv("HOME", t.TempDir())
		if initErr := InitDatabase(); initErr != nil {
			t.Skipf("database is not initialized: %v", initErr)
		}
	}
	loc := time.FixedZone("CST", 8*60*60)
	now := time.Date(2026, 8, 19, 15, 42, 0, 0, loc)
	quota := NewRelayQuotaService()
	quota.SetClockForTest(func() time.Time { return now }, func() *time.Location { return loc })
	key := &CodexRelayKey{ID: "status-read-" + now.Format("150405.000000000"), TokenLimit: 100, QuotaPeriod: RelayQuotaPeriodMonthly}
	defer func() {
		db, _ := xdb.DB("default")
		_, _ = db.Exec("DELETE FROM relay_key_quota_state WHERE relay_key_id = ?", key.ID)
	}()
	status, err := quota.Status(key)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.TrackingStarted || status.WindowStartedAt != "2026-08-01T00:00:00+08:00" {
		t.Fatalf("status should be read-only before first call: %+v", status)
	}
	db, err := xdb.DB("default")
	if err != nil {
		t.Fatalf("quota db: %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM relay_key_quota_state WHERE relay_key_id = ?", key.ID).Scan(&count); err != nil {
		t.Fatalf("state count: %v", err)
	}
	if count != 0 {
		t.Fatalf("status unexpectedly created state row: %d", count)
	}
}

func TestRelayQuotaCheckUnlimitedKeySkipsMutex(t *testing.T) {
	quota := NewRelayQuotaService()
	key := &CodexRelayKey{ID: "unlimited-check", TokenLimit: 0, USDLimit: "", QuotaPeriod: RelayQuotaPeriodOnce}

	// 模拟一个进行中的结算事务持锁：无限额 key 的 Check 必须不等锁直接放行。
	quota.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		decision, err := quota.Check(key)
		if err != nil || !decision.Allowed {
			t.Errorf("unlimited check: allowed=%v err=%v", decision.Allowed, err)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("unlimited-key Check blocked behind the quota mutex")
	}
	quota.mu.Unlock()
}

func TestRelayQuotaUnlimitedKeySettlesAsynchronously(t *testing.T) {
	setupRelayTestEnv(t)
	keyService := &CodexRelayKeyService{path: filepath.Join(t.TempDir(), "keys.json")}
	created, err := keyService.CreateKey("async-settle-test")
	if err != nil {
		t.Fatalf("create test key: %v", err)
	}
	// 无限额 key：不限 token、不限美元。
	key, err := keyService.GetKeyByID(created.ID)
	if err != nil {
		t.Fatalf("reload test key: %v", err)
	}
	if relayQuotaHasLimits(key) {
		t.Fatal("test key should be unlimited")
	}
	quota := NewRelayQuotaService()
	quota.settleKeyLookup = func(keyID string) *CodexRelayKey {
		found, lookupErr := keyService.GetKeyByID(keyID)
		if lookupErr != nil {
			return nil
		}
		return found
	}
	if _, err := quota.UpsertModelPrice(RelayModelPrice{
		Model: "async-settle-model", Input: "1", CachedInput: "0", Output: "2", ReasoningOutput: "4",
	}); err != nil {
		t.Fatalf("configure model price: %v", err)
	}
	defer func() {
		db, _ := xdb.DB("default")
		if db != nil {
			_, _ = db.Exec("DELETE FROM relay_key_quota_state WHERE relay_key_id = ?", key.ID)
			_, _ = db.Exec("DELETE FROM relay_key_quota_settlement WHERE relay_key_id = ?", key.ID)
			_, _ = db.Exec("DELETE FROM relay_model_price WHERE model = ?", "async-settle-model")
		}
	}()

	sse := "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":8}}}\n\n"
	transport := &quotaFakeRoundTripper{responses: []string{sse}}
	relay := &ProviderRelayService{
		httpClient:     &http.Client{Transport: transport},
		codexRelayKeys: keyService,
		relayQuota:     quota,
	}
	tracker := &codexQuotaAttemptTracker{
		service: relay, keyID: key.ID, provider: "fake", model: "async-settle-model",
	}
	ctx := withCodexQuotaAttemptTracker(context.Background(), tracker)
	response, err := relay.postCodexResponsesRequest(ctx, "http://quota.invalid/responses", nil,
		map[string]string{"Content-Type": "application/json"}, []byte(`{"model":"async-settle-model"}`), "fake")
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	consumeQuotaResponse(t, response)

	// settleLog 应立即返回，用量由后台 worker 落库。无限额 key 不建 state
	// 行（ensureStateTx 跳过），usage 记录在 settlement 表——轮询该表直到出现。
	db, err := xdb.DB("default")
	if err != nil {
		t.Fatalf("quota db: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var total int64
		if err := db.QueryRow(
			"SELECT COALESCE(SUM(total_tokens), 0) FROM relay_key_quota_settlement WHERE relay_key_id = ?", key.ID,
		).Scan(&total); err != nil {
			t.Fatalf("settlement sum: %v", err)
		}
		if total >= 20 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("async settlement never landed: total=%d", total)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRelayQuotaSettleQueueOverflowDrops(t *testing.T) {
	quota := NewRelayQuotaService()
	quota.settleQueue = nil // 停掉 worker，让队列容量完全可控
	quota.settleQueue = make(chan relaySettleJob, 2)
	for i := 0; i < 2; i++ {
		quota.enqueueUnlimitedSettle(relaySettleJob{keyID: "k", attemptID: fmt.Sprintf("attempt-%d", i)})
	}
	quota.enqueueUnlimitedSettle(relaySettleJob{keyID: "k", attemptID: "attempt-overflow"})
	quota.mu.Lock()
	dropped := quota.settleDropped
	quota.mu.Unlock()
	if dropped != 1 {
		t.Fatalf("dropped=%d, want 1", dropped)
	}
	if len(quota.settleQueue) != 2 {
		t.Fatalf("queue length=%d, want 2", len(quota.settleQueue))
	}
}

func TestClaudeUsageParserDoesNotDoubleCountCumulativeSSEUsage(t *testing.T) {
	var usage ReqeustLog
	parseEventPayload("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"cache_creation_input_tokens\":120,\"cache_read_input_tokens\":805000,\"output_tokens\":1}}}\n\n"+
		"data: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":3,\"cache_creation_input_tokens\":120,\"cache_read_input_tokens\":805000,\"output_tokens\":512}}\n", ClaudeCodeParseTokenUsageFromResponse, &usage)
	if usage.InputTokens != 3 || usage.OutputTokens != 512 || usage.CacheCreateTokens != 120 || usage.CacheReadTokens != 805000 {
		t.Fatalf("unexpected claude usage: %+v", usage)
	}

	// message_delta that only reports output_tokens must keep message_start input totals.
	usage = ReqeustLog{}
	parseEventPayload("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":7,\"cache_read_input_tokens\":50,\"output_tokens\":1}}}\n\n"+
		"data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":40}}\n", ClaudeCodeParseTokenUsageFromResponse, &usage)
	if usage.InputTokens != 7 || usage.OutputTokens != 40 || usage.CacheReadTokens != 50 {
		t.Fatalf("unexpected claude usage with output-only delta: %+v", usage)
	}
}

func TestRelayQuotaGPT6ReasoningPrices(t *testing.T) {
	setupRelayTestEnv(t)
	if err := ensureRelayQuotaTables(); err != nil {
		t.Fatal(err)
	}
	quota := NewRelayQuotaService()
	usage := RelayQuotaUsage{InputTokens: 1_000_000, CachedInputTokens: 800_000, OutputTokens: 100_000, ReasoningOutputTokens: 40_000}
	for _, tc := range []struct {
		model string
		want  int64
	}{
		{"gpt-6.3-astra", 7_800_000_000},
		{"gpt-6.3-astra-high", 7_800_000_000},
		{"gpt-6.1-sol", 4_400_000_000},
		{"gpt-6.1-sol-XHIGH", 4_400_000_000},
		{"accounting-unknown-model", 0},
		{"gpt-6.1-sol-unknown-high", 0},
		{"gpt-6.1-sol-high-low", 0},
	} {
		price, found, err := quota.lookupModelPrice(tc.model)
		if err != nil || found != (tc.want > 0) {
			t.Fatalf("%s lookup: price=%+v found=%t err=%v", tc.model, price, found, err)
		}
		got, priced, err := calculateRelayCostNanoUSD(usage, price)
		if err != nil || priced != found || got != tc.want {
			t.Errorf("%s: nano USD=%d want=%d priced=%t err=%v", tc.model, got, tc.want, priced, err)
		}
	}
}
