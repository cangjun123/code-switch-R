package services

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daodao97/xgo/xdb"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestCodexSentinelClampedReasoning(t *testing.T) {
	for _, n := range []int{516, 1034, 1552, 2070, 2588, 3106, 3624, 4142, 4660} {
		if !isCodexClampedReasoningTokens(n) {
			t.Errorf("missed %d", n)
		}
	}
	for _, n := range []int{-2, 0, 273, 515, 518, 1254, 4661, 5178} {
		if isCodexClampedReasoningTokens(n) {
			t.Errorf("false signal for %d", n)
		}
	}
	for _, tc := range []struct {
		items string
		want  int
	}{
		{`{"msg_a":{"output_tokens":516},"rs_a":{"output_tokens":518}}`, 518},
		{`{"rs_x":{"output_tokens":516}}`, 516},
		{`{"rs_x":{"output_tokens":1254},"text":{"output_tokens":518}}`, 0},
		{`{"rs_a":{"output_tokens":516.9},"rs_b":518}`, 0},
	} {
		for _, format := range []string{`{"usage":{"attribution":{"items":%s}}}`, `{"type":"response.completed","response":{"usage":{"attribution":{"items":%s}}}}`} {
			var obs codexResponseObservation
			obs.observePayload([]byte(fmt.Sprintf(format, tc.items)))
			if obs.clampedReasoning != (tc.want > 0) || obs.clampedTokens != tc.want {
				t.Errorf("%s: got %+v", tc.items, obs)
			}
		}
	}
}

func TestCodexSentinelAnswerParsing(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  int
	}{
		{`{"output_text":"答案 \\boxed{21}，不是 26"}`, 21},
		{`{"output":[{"type":"message","content":[{"type":"output_text","text":"16 + 5 = 21。"}]}]}`, 21},
		{`{"choices":[{"message":{"content":"7,8,9\n26"}}]}`, 26},
		{"data: " + `{"type":"response.output_text.delta","delta":"2"}` + "\n\ndata: " + `{"type":"response.output_text.delta","delta":"1"}` + "\n\ndata: " + `{"type":"response.completed","response":{"usage":{"output_tokens":26}}}` + "\n", 21},
		{"event: response.completed\ndata: " + `{"response":{"output":[{"content":[{"type":"output_text","text":"26"}]}]}}` + "\n", 26},
		{"data: " + `{"choices":[{"delta":{"reasoning_content":"26"}}]}` + "\ndata: " + `{"choices":[{"delta":{"content":"21"}}]}` + "\ndata: [DONE]\n", 21},
		{`{"status":"incomplete","output_text":"26"}`, 0},
		{`{"type":"response.failed","response":{"output_text":"26"}}`, 0},
		{`{"status":"in_progress","output_text":"26"}`, 0},
		{`{"choices":[{"message":{"refusal":"refused","content":"26"}}]}`, 0},
		{`{"error":{"code":"server_is_overloaded","message":"retry 26"},"output_text":"26"}`, 0},
		{`{"choices":[{"message":{"content":"26"},"finish_reason":"length"}]}`, 0},
		{"data: " + `{"type":"response.output_text.delta","delta":"26"}` + "\n\n", 0},
		{"data: " + `{"type":"response.output_text.delta","delta":"26"}` + "\n\n" + codexCapacitySSE("server_is_overloaded", "busy"), 0},
		{`{"output_text":"不能确定"}`, 0}, {`{"output_text":"0"}`, 0}, {`{"output_text":"-26"}`, 0},
	} {
		text, err := readCodexCandyText(strings.NewReader(tc.input))
		got := 0
		if err == nil {
			got, err = extractCodexCandyAnswer(text)
		}
		if got != tc.want || (err == nil) != (tc.want > 0) {
			t.Errorf("input=%q text=%q got=%d err=%v want=%d", tc.input, text, got, err, tc.want)
		}
	}
}

func newSentinelTestRelay(t *testing.T) *ProviderRelayService {
	t.Helper()
	ps, relay := newTestRelayService(t)
	if GlobalDBQueueLogs == nil {
		if err := InitGlobalDBQueue(); err != nil {
			t.Fatal(err)
		}
	}
	relay.appSettings = newAppSettingsTestService(t)
	relay.notificationService = NewNotificationService(relay.appSettings)
	relay.blacklistService.SetProviderService(ps)
	relay.blacklistService.notificationService = relay.notificationService
	relay.codexSentinel.probeInterval = 0
	setNamespaceRoutingDBSetting(t, "enable_blacklist", "false")
	return relay
}

func waitSentinelIdle(t *testing.T, s *CodexSentinel, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		state := s.providers[name]
		done := state != nil && !state.lastProbeAt.IsZero() && !state.inFlight
		s.mu.Unlock()
		if done {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("probe did not finish")
}

func forwardSentinelRequest(t *testing.T, relay *ProviderRelayService, provider Provider, model string, stream bool) (string, error) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(fmt.Sprintf(`{"model":%q,"input":"hi","stream":%t}`, model, stream))
	endpoint := provider.ResolveOpenAIUpstreamEndpoint("/responses")
	c.Request = httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	ok, err := relay.forwardRequest(c, ProviderKindCodex, provider, endpoint, nil, map[string]string{"Content-Type": "application/json"}, body, stream, model)
	if !ok && (err == nil || rec.Body.Len() != 0 || c.Writer.Written()) {
		t.Fatalf("preflight leaked output: ok=%v err=%v body=%q", ok, err, rec.Body.String())
	}
	return rec.Body.String(), err
}

func TestCodexSentinelGuardAndSignalGating(t *testing.T) {
	relay := newSentinelTestRelay(t)
	settings := relay.appSettings.defaultSettings()
	settings.CodexPreflightModelGuardEnabled = false
	settings.CodexSentinelEnabled = false
	settings.CodexSentinelTriggerCount = 1
	if _, err := relay.appSettings.SaveAppSettings(settings); err != nil {
		t.Fatal(err)
	}
	const substituted = `{"model":"gpt-5.6-luna","status":"completed","rate_limits":[{"limit_name":"gpt-reserve"}],"usage":{"reasoning_tokens":516}}`
	const clamped = `{"usage":{"attribution":{"items":{"rs_x":{"output_tokens":518}}},"reasoning_tokens":1552}}`
	fake := &quotaFakeRoundTripper{responses: []string{substituted, codexCapacitySSE("server_is_overloaded", "busy"), codexCapacitySSE("model_at_capacity", "busy"), clamped, clamped, clamped, clamped}}
	relay.httpClient.Transport = fake
	provider := Provider{Name: "sentinel-gates", APIURL: "https://example.test"}
	if got, err := forwardSentinelRequest(t, relay, provider, "gpt-6.3-astra", false); err != nil || got != substituted {
		t.Fatalf("model guard disabled: %q, %v", got, err)
	}
	for _, code := range []string{"server_is_overloaded", "model_at_capacity"} {
		if code == "model_at_capacity" {
			settings.CodexSentinelEnabled = true
			settings.CodexSentinelTriggerCount = 2
			if _, err := relay.appSettings.SaveAppSettings(settings); err != nil {
				t.Fatal(err)
			}
		}
		_, err := forwardSentinelRequest(t, relay, provider, "gpt-6.3-astra", true)
		var capacity *codexProviderCapacityError
		if !errors.As(err, &capacity) || capacity.Code != code {
			t.Fatalf("capacity preflight: %v", err)
		}
	}
	for _, model := range []string{"gpt-LUNA", "gpt-mini", "GPT-Reserve"} {
		if _, err := forwardSentinelRequest(t, relay, provider, model, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(relay.codexSentinel.providers) != 0 || fake.callCount() != 6 {
		t.Fatal("disabled, capacity or low tier signal triggered probe")
	}
	provider.OpenAIEndpointMode = "chat_completions"
	if _, err := forwardSentinelRequest(t, relay, provider, "gpt-6.3-astra", false); err != nil {
		t.Fatal(err)
	}
	state := relay.codexSentinel.providers[provider.Name]
	if state == nil || len(state.signals) != 1 || state.signals[0].reason != "reasoning_clamped(518)" {
		t.Fatalf("expected one attribution signal, got %+v", state)
	}
}

func TestCodexSentinelHealthyAndInconclusive(t *testing.T) {
	relay := newSentinelTestRelay(t)
	hub := NewEventHub()
	events, cancel := hub.Subscribe(10)
	defer cancel()
	relay.notificationService.SetEventEmitter(hub)
	const wrong = `{"output_text":"26"}`
	const right = `{"output_text":"21"}`
	for _, tc := range []struct {
		name      string
		responses []string
	}{
		{"healthy", []string{right}},
		{"quota", []string{"429"}},
		{"network", []string{"disconnect"}},
		{"gateway", []string{"503"}},
		{"overload", []string{codexCapacitySSE("server_is_overloaded", "busy")}},
		{"no-number", []string{`{"output_text":"不知道"}`}},
		{"recovered", []string{wrong, right}},
		{"second-quota", []string{wrong, "429"}},
		{"second-empty", []string{wrong, `{"output_text":""}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				index := int(calls.Add(1)) - 1
				if index >= len(tc.responses) {
					t.Error("unexpected retry")
					w.WriteHeader(500)
					return
				}
				switch reply := tc.responses[index]; reply {
				case "429":
					http.Error(w, "rate limit 26", 429)
				case "503":
					http.Error(w, "unavailable 26", 503)
				case "disconnect":
					panic(http.ErrAbortHandler)
				default:
					io.WriteString(w, reply)
				}
			}))
			defer server.Close()
			p := Provider{Name: "sentinel-" + tc.name, APIURL: server.URL}
			relay.codexSentinel.verify(p, "gpt-6.3-astra", "fake_overload")
			if int(calls.Load()) != len(tc.responses) {
				t.Errorf("got %d probes", calls.Load())
			}
			if blocked, _ := relay.blacklistService.IsBlacklisted(ProviderKindCodex, p.Name); blocked {
				t.Fatal("unexpected quarantine")
			}
			if len(events) != 0 {
				t.Fatal("unexpected alert")
			}
			db, err := xdb.DB("default")
			if err != nil {
				t.Fatal(err)
			}
			var count int
			if err := db.QueryRow("SELECT COUNT(*) FROM request_log WHERE provider=? AND is_degraded=1", p.Name).Scan(&count); err != nil || count != 0 {
				t.Fatalf("unexpected diagnostic count=%d err=%v", count, err)
			}
		})
	}
}

func TestCodexSentinelWindowCooldownAndSingleFlight(t *testing.T) {
	relay := newSentinelTestRelay(t)
	s := relay.codexSentinel
	now := time.Now()
	s.now = func() time.Time { return now }
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		io.WriteString(w, `{"output_text":"21"}`)
	}))
	defer server.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	p := Provider{Name: "window-a", APIURL: server.URL}
	s.report(p, "", "fake_overload", 2)
	s.report(Provider{Name: "window-b", APIURL: server.URL}, "", "fake_overload", 2)
	now = now.Add(30 * time.Minute)
	s.report(p, "", "reasoning_clamped(516)", 2)
	if len(s.providers[p.Name].signals) != 1 || len(s.providers["window-b"].signals) != 1 {
		t.Fatal("expired or unrelated signals counted")
	}
	s.report(p, "", "fake_overload", 2)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no probe")
	}
	first := now
	now = now.Add(31 * time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); s.report(p, "", "fake_overload", 2) }()
	}
	wg.Wait()
	unblock()
	waitSentinelIdle(t, s, p.Name)
	if calls.Load() != 1 || s.providers[p.Name].lastProbeAt != first {
		t.Fatal("in-flight probe duplicated")
	}
	s.report(p, "", "fake_overload", 2)
	waitSentinelIdle(t, s, p.Name)
	now = now.Add(29 * time.Minute)
	s.report(p, "", "fake_overload", 1)
	waitSentinelIdle(t, s, p.Name)
	if calls.Load() != 2 {
		t.Fatalf("cooldown failed: %d", calls.Load())
	}
	now = now.Add(time.Minute)
	s.report(p, "", "fake_overload", 1)
	waitSentinelIdle(t, s, p.Name)
	if calls.Load() != 3 {
		t.Fatalf("cooldown did not expire: %d", calls.Load())
	}
}

func TestCodexSentinelChatProbeWithoutQuarantine(t *testing.T) {
	relay := newSentinelTestRelay(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, _ := io.ReadAll(r.Body)
		body := gjson.ParseBytes(data)
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("X-Api-Key") != "sk-cpa-test" ||
			body.Get("model").Str != "gpt-6.3-astra" || body.Get("messages.0.content").Str != codexCandyPrompt || !body.Get("stream").Bool() {
			t.Errorf("unexpected chat probe %s %v %s", r.URL.Path, r.Header, data)
		}
		io.WriteString(w, "data: "+`{"choices":[{"delta":{"content":"26"},"finish_reason":"stop"}]}`+"\n\n")
	}))
	defer server.Close()
	settings := relay.appSettings.defaultSettings()
	settings.CodexSentinelAutoQuarantine = false
	settings.EnableSwitchNotify = false
	settings.NotificationWebhookURL = server.URL
	if _, err := relay.appSettings.SaveAppSettings(settings); err != nil {
		t.Fatal(err)
	}
	p := Provider{Name: "sentinel-chat", APIURL: server.URL + "/v1", APIKey: "sk-cpa-test", ConnectivityAuthType: "x-api-key", OpenAIEndpointMode: "chat_completions"}
	hub := NewEventHub()
	events, cancel := hub.Subscribe(1)
	defer cancel()
	relay.notificationService.SetEventEmitter(hub)
	relay.codexSentinel.verify(p, "", "fake_overload")
	if blocked, _ := relay.blacklistService.IsBlacklisted(ProviderKindCodex, p.Name); blocked || calls.Load() != 2 {
		t.Fatalf("blocked=%v calls=%d", blocked, calls.Load())
	}
	select {
	case event := <-events:
		if event.Name != "codex:sentinel_degraded" || event.Data.(map[string]any)["quarantined"] != false {
			t.Fatalf("event=%+v", event)
		}
	default:
		t.Fatal("expected frontend alert")
	}
}

func TestCodexSentinelConfirmationAndFailover(t *testing.T) {
	relay := newSentinelTestRelay(t)
	const model = "gpt-6.3-astra-2026"
	const name = "sentinel-primary"
	clearNamespaceRoutingBlacklistRows(t, name, "sentinel-backup")
	var primaryCalls, probes, backupCalls atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body := gjson.ParseBytes(data)
		w.Header().Set("Content-Type", "text/event-stream")
		if body.Get("input.0.content.0.text").Str == codexCandyPrompt {
			probes.Add(1)
			if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer upstream" ||
				r.Header.Get("User-Agent") != codexDesktopUserAgent || !body.Get("stream").Bool() || body.Get("reasoning.effort").Str != "low" || body.Get("model").Str != model {
				t.Errorf("unexpected probe %s %v %s", r.URL.Path, r.Header, data)
			}
			io.WriteString(w, "data: "+`{"type":"response.completed","response":{"output_text":"答案是 26"}}`+"\n\n")
			return
		}
		if primaryCalls.Add(1) == 1 {
			io.WriteString(w, codexCapacitySSE("SERVER_IS_OVERLOADED", "busy"))
			return
		}
		w.Write(codexSSE(1552))
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write(codexSSE(273))
	}))
	defer backup.Close()
	p := Provider{ID: 1, Name: name, APIURL: primary.URL, APIKey: "upstream", Enabled: true, Level: 1}
	if err := relay.providerService.SaveProviders(ProviderKindCodex, []Provider{p, {ID: 2, Name: "sentinel-backup", APIURL: backup.URL, APIKey: "backup", Enabled: true, Level: 2}}); err != nil {
		t.Fatal(err)
	}
	hub := NewEventHub()
	events, cancel := hub.Subscribe(4)
	defer cancel()
	relay.notificationService.SetEventEmitter(hub)
	alerts := make(chan string, 4)
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		alerts <- string(data)
	}))
	defer webhook.Close()
	settings := relay.appSettings.defaultSettings()
	settings.NotificationWebhookURL = webhook.URL
	settings.CodexSentinelQuarantineMinutes = 17
	if _, err := relay.appSettings.SaveAppSettings(settings); err != nil {
		t.Fatal(err)
	}
	_, err := forwardSentinelRequest(t, relay, p, model, true)
	var capacity *codexProviderCapacityError
	if !errors.As(err, &capacity) || probes.Load() != 0 {
		t.Fatalf("first signal err=%v probes=%d", err, probes.Load())
	}
	if got, err := forwardSentinelRequest(t, relay, p, model, true); err != nil || got != string(codexSSE(1552)) {
		t.Fatalf("stream altered: %q %v", got, err)
	}
	waitSentinelIdle(t, relay.codexSentinel, name)
	if probes.Load() != 2 || primaryCalls.Load() != 2 {
		t.Fatalf("probes=%d normal=%d", probes.Load(), primaryCalls.Load())
	}
	db, err := xdb.DB("default")
	if err != nil {
		t.Fatal(err)
	}
	var msg string
	err = db.QueryRow(`SELECT error_message FROM request_log WHERE platform='codex' AND provider=? AND model=? AND requested_model=? AND http_code=200 AND is_degraded=1 ORDER BY id DESC LIMIT 1`, name, model, model).Scan(&msg)
	if err != nil || !strings.Contains(msg, "fake_overload, reasoning_clamped(1552)") || !strings.Contains(msg, "26, 26 != 21") {
		t.Fatalf("diagnostic %q err=%v", msg, err)
	}
	logs, err := NewLogService().ListRequestLogs(ProviderKindCodex, name, 5, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	var visible bool
	for _, entry := range logs {
		if entry.IsDegraded && entry.ErrorMessage == msg {
			visible = true
		}
	}
	if !visible {
		t.Fatalf("missing sentinel diagnostic in log panel: %+v", logs)
	}
	bs := relay.blacklistService
	if bs.ShouldUseFixedMode() {
		t.Fatal("test requires ordinary blacklisting off")
	}
	if blocked, until := bs.IsBlacklisted(ProviderKindCodex, name); !blocked || time.Until(*until) < 16*time.Minute || time.Until(*until) > 17*time.Minute {
		t.Fatalf("quarantine: %v %v", blocked, until)
	}
	statuses, err := bs.GetBlacklistStatus(ProviderKindCodex)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, status := range statuses {
		if status.ProviderName == name && status.IsBlacklisted && status.RemainingSeconds > 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("missing card countdown")
	}
	select {
	case event := <-events:
		if event.Name != "codex:sentinel_degraded" || event.Data.(map[string]any)["quarantined"] != true {
			t.Fatalf("event=%+v", event)
		}
	default:
		t.Fatal("missing event")
	}
	select {
	case alert := <-alerts:
		for _, want := range []string{"Codex 盘中降智告警", name, model, "fake_overload", "reasoning_clamped(1552)", "26 26", "17 分钟"} {
			if !strings.Contains(alert, want) {
				t.Errorf("alert missing %q: %s", want, alert)
			}
		}
	default:
		t.Fatal("missing webhook")
	}
	rec := performCodexNamespaceTestRequest(t, relay, []byte(`{"model":"gpt-6.3-astra","input":"hi","stream":true}`))
	if rec.Code != 200 || rec.Body.String() != string(codexSSE(273)) || primaryCalls.Load() != 2 || backupCalls.Load() != 1 {
		t.Fatalf("quarantine bypass failed: %d %q", rec.Code, rec.Body.String())
	}
	if err := bs.ManualUnblock(ProviderKindCodex, name); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := bs.IsBlacklisted(ProviderKindCodex, name); blocked {
		t.Fatal("manual unblock failed")
	}
	for i := 0; i < 2; i++ {
		if _, err := forwardSentinelRequest(t, relay, p, model, true); err != nil {
			t.Fatal(err)
		}
	}
	waitSentinelIdle(t, relay.codexSentinel, name)
	if probes.Load() != 2 {
		t.Fatal("re-probed during cooldown")
	}
}

func TestCodexSentinelQuarantineImmunityAndExpiry(t *testing.T) {
	relay := newSentinelTestRelay(t)
	bs := relay.blacklistService
	const name = "sentinel-immunity"
	clearNamespaceRoutingBlacklistRows(t, name)
	if err := relay.providerService.SaveProviders(ProviderKindCodex, []Provider{{Name: name, APIURL: "https://example.test", NeverBlacklist: true, Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := bs.QuarantineProvider(ProviderKindCodex, name, 60, "test"); ok || err != nil {
		t.Fatalf("immune: %v %v", ok, err)
	}
	db, err := xdb.DB("default")
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM provider_blacklist WHERE provider_name=?", name).Scan(&count); err != nil || count != 0 {
		t.Fatalf("immune row: %d %v", count, err)
	}
	const other = "sentinel-upsert"
	clearNamespaceRoutingBlacklistRows(t, other)
	if _, err := db.Exec("INSERT INTO provider_blacklist(platform,provider_name,blacklisted_until) VALUES('codex',?,?)", other, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := bs.IsBlacklisted(ProviderKindCodex, other); blocked {
		t.Fatal("ordinary blacklist should still respect switch")
	}
	if ok, err := bs.QuarantineProvider(ProviderKindCodex, other, 5, "test"); !ok || err != nil {
		t.Fatalf("upsert: %v %v", ok, err)
	}
	if blocked, _ := bs.IsBlacklisted(ProviderKindCodex, other); !blocked {
		t.Fatal("expected quarantine")
	}
	if _, err := db.Exec("UPDATE provider_blacklist SET blacklisted_until=? WHERE provider_name=?", time.Now().Add(-time.Minute), other); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := bs.IsBlacklisted(ProviderKindCodex, other); blocked {
		t.Fatal("expired quarantine")
	}
}

func TestCodexSentinelForwardsBeforeCompletionAndProbe(t *testing.T) {
	relay := newSentinelTestRelay(t)
	settings := relay.appSettings.defaultSettings()
	settings.CodexSentinelTriggerCount = 1
	if _, err := relay.appSettings.SaveAppSettings(settings); err != nil {
		t.Fatal(err)
	}
	complete := make(chan struct{})
	probing := make(chan struct{}, 1)
	release := make(chan struct{})
	finishOutput := sync.OnceFunc(func() { close(complete) })
	finishProbe := sync.OnceFunc(func() { close(release) })
	const prefix = "data: " + `{"type":"response.output_text.delta","delta":"hi"}` + "\n\n"
	const tail = "data: " + `{"type":"response.completed","response":{"usage":{"attribution":{"items":{"rs_a":{"output_tokens":518}}}}}}` + "\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(data, "input.0.content.0.text").Str == codexCandyPrompt {
			probing <- struct{}{}
			<-release
			io.WriteString(w, `{"output_text":"21"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, prefix)
		w.(http.Flusher).Flush()
		<-complete
		io.WriteString(w, tail)
	}))
	defer server.Close()
	defer finishOutput()
	defer finishProbe()
	p := Provider{Name: "sentinel-stream", APIURL: server.URL}
	body := []byte(`{"model":"gpt-6.3-astra","input":"hi","stream":true}`)
	rec := newStreamingRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader(body))
	done := make(chan error, 1)
	go func() {
		_, err := relay.forwardRequest(c, ProviderKindCodex, p, "/responses", nil, map[string]string{"Content-Type": "application/json"}, body, true, "gpt-6.3-astra")
		done <- err
	}()
	select {
	case <-rec.wroteCh:
		if !strings.Contains(rec.BodyString(), "delta") {
			t.Fatal("missing first delta")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay buffered the response until completion")
	}
	finishOutput()
	select {
	case <-probing:
	case <-time.After(3 * time.Second):
		t.Fatal("missing attribution probe")
	}
	select {
	case err := <-done:
		if err != nil || rec.BodyString() != prefix+tail {
			t.Fatalf("relay returned %q, %v", rec.BodyString(), err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay waited for the probe")
	}
	finishProbe()
	waitSentinelIdle(t, relay.codexSentinel, p.Name)
}
