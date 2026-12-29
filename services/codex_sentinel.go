package services

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	codexSentinelWindow = 30 * time.Minute
	codexProbeCooldown  = 30 * time.Minute
	codexCandyAnswer    = 21
	codexCandyPrompt    = `袋子里有圆形和五角星形两种形状的糖果，可以通过手感区分形状，但摸不出味道：
- 圆形糖果：苹果味 7 颗、桃子味 6 颗、西瓜味 8 颗；
- 五角星形糖果：苹果味 5 颗、桃子味 6 颗、西瓜味 4 颗。
现在闭着眼睛取糖果，要求取出的糖果里一定能找出两颗形状不同、但味道相同（且都不能是西瓜味，只能同为苹果味或同为桃子味）的糖果配成一对。
请简要推导最少需要取出多少颗糖果才能保证一定配对成功，并在最后一行只输出最终阿拉伯数字。`
)

type codexSignal struct {
	at     time.Time
	reason string
}

type codexSentinelState struct {
	signals     []codexSignal
	inFlight    bool
	lastProbeAt time.Time
}

// CodexSentinel 只在命中被动信号时更新短窗口。锁内不做 I/O 或等待探测结果。
type CodexSentinel struct {
	relay         *ProviderRelayService
	mu            sync.Mutex
	providers     map[string]*codexSentinelState
	now           func() time.Time
	probeInterval time.Duration
}

func newCodexSentinel(relay *ProviderRelayService) *CodexSentinel {
	return &CodexSentinel{relay: relay, providers: make(map[string]*codexSentinelState), now: time.Now, probeInterval: 2 * time.Second}
}

func isCodexClampedReasoningTokens(n int) bool {
	return n >= 516 && n <= 4660 && (n-516)%518 == 0
}

func codexClampedAttributionTokens(payload []byte) int {
	for _, path := range []string{"response.usage.attribution.items", "usage.attribution.items"} {
		items := gjson.GetBytes(payload, path)
		if !items.IsObject() {
			continue
		}
		var hit int
		items.ForEach(func(key, item gjson.Result) bool {
			if !strings.HasPrefix(key.Str, "rs_") || !item.IsObject() {
				return true
			}
			tokens := item.Get("output_tokens")
			if tokens.Type == gjson.Number && (tokens.Num == 516 || tokens.Num == 518) {
				hit = int(tokens.Num)
				return false
			}
			return true
		})
		if hit != 0 {
			return hit
		}
	}
	return 0
}

func codexSentinelEligible(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(model, "/"); i >= 0 {
		model = model[i+1:]
	}
	if model == "" {
		return false
	}
	for _, excluded := range []string{"luna", "mini", "reserve", "nano", "flash", "image", "audio", "realtime", "tts", "transcribe", "embedding"} {
		if strings.Contains(model, excluded) {
			return false
		}
	}
	return strings.HasPrefix(model, "gpt-5") ||
		strings.HasPrefix(model, "gpt-6") ||
		strings.HasPrefix(model, "o1") ||
		strings.HasPrefix(model, "o3") ||
		strings.HasPrefix(model, "o4") ||
		strings.HasPrefix(model, "codex")
}

func (s *CodexSentinel) report(provider Provider, model, reason string, threshold int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	state := s.providers[provider.Name]
	if state == nil {
		state = &codexSentinelState{}
		s.providers[provider.Name] = state
	}
	// 阈值最多为 5。即使冷却期内持续收到信号，也只需保留最近 5 条。
	for len(state.signals) > 0 && (len(state.signals) >= 5 || now.Sub(state.signals[0].at) >= codexSentinelWindow) {
		state.signals = state.signals[1:]
	}
	state.signals = append(state.signals, codexSignal{now, reason})
	if len(state.signals) < threshold || state.inFlight || (!state.lastProbeAt.IsZero() && now.Sub(state.lastProbeAt) < codexProbeCooldown) {
		return
	}
	state.inFlight, state.lastProbeAt = true, now
	signals := state.signals
	state.signals = nil
	go func() {
		defer func() {
			s.mu.Lock()
			state.inFlight = false
			s.mu.Unlock()
		}()
		reasons := make([]string, len(signals))
		for i, signal := range signals {
			reasons[i] = signal.reason
		}
		s.verify(provider, model, strings.Join(reasons, ", "))
	}()
}

func (s *CodexSentinel) verify(provider Provider, model, trigger string) {
	if strings.TrimSpace(model) == "" || !codexSentinelEligible(model) {
		model = "gpt-6.3-astra"
	}
	start := time.Now()
	var answers [2]int
	for i := range answers {
		if i > 0 {
			time.Sleep(s.probeInterval)
		}
		if !s.relay.appSettings.codexSettings().CodexSentinelEnabled {
			return
		}
		answer, err := s.probe(provider, model)
		if err != nil {
			log.Printf("[Codex Sentinel] %s 第 %d 轮无结论: %v", provider.Name, i+1, err)
			return
		}
		if answer == codexCandyAnswer {
			log.Printf("[Codex Sentinel] %s 第 %d 轮通过", provider.Name, i+1)
			return
		}
		answers[i] = answer
	}

	settings := s.relay.appSettings.codexSettings()
	if !settings.CodexSentinelEnabled {
		return
	}
	message := fmt.Sprintf("[Codex Sentinel] 盘中哨兵确诊隐性降智: 触发=%s, 糖果复核连续2次答错(%d, %d != 21)", trigger, answers[0], answers[1])
	log.Printf("%s %s", provider.Name, message)
	writeAttemptLog(&ReqeustLog{
		Platform: ProviderKindCodex, Provider: provider.Name, Model: model, RequestedModel: model,
		HttpCode: http.StatusOK, IsDegraded: true, ErrorMessage: message,
	}, start)

	quarantined := false
	minutes := settings.CodexSentinelQuarantineMinutes
	if bs := s.relay.blacklistService; bs != nil && settings.CodexSentinelAutoQuarantine && minutes > 0 {
		var err error
		quarantined, err = bs.QuarantineProvider(ProviderKindCodex, provider.Name, minutes, message)
		if err != nil {
			log.Printf("[Codex Sentinel] %s 隔离失败: %v", provider.Name, err)
		}
	}
	if ns := s.relay.notificationService; ns != nil {
		ns.NotifyCodexDegradation(provider.Name, model, trigger, answers[:], quarantined, minutes)
	}
}

// 直连触发信号的上游，不经过调度、重试、会话或用户配额。每轮只发一个请求。
func (s *CodexSentinel) probe(provider Provider, model string) (int, error) {
	endpoint := provider.ResolveOpenAIUpstreamEndpoint("/responses")
	var body []byte
	var err error
	if provider.GetOpenAIEndpointMode() == OpenAIEndpointModeChatCompletions || classifyOpenAIEndpoint(endpoint) == OpenAIEndpointModeChatCompletions {
		body, err = buildOpenAIChallengeBody(model, codexCandyPrompt, true)
	} else {
		body, err = buildResponsesChallengeBody(model, codexCandyPrompt, true)
		if err == nil {
			body, err = sjson.SetBytes(body, "reasoning.effort", "low")
		}
	}
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, joinURL(provider.APIURL, endpoint), bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", codexDesktopUserAgent)
	if provider.APIKey != "" {
		key, value := completionAuthHeader(provider.ConnectivityAuthType, provider.APIKey)
		req.Header.Set(key, value)
	}
	resp, err := s.relay.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	text, err := readCodexCandyText(resp.Body)
	if err != nil {
		return 0, err
	}
	return extractCodexCandyAnswer(text)
}

var (
	codexBoxedAnswer = regexp.MustCompile(`\\boxed\s*\{\s*([0-9]+)\s*\}`)
	codexFinalNumber = regexp.MustCompile(`(?:^|[^0-9.\-])([0-9]+)[^0-9]*$`)
)

func extractCodexCandyAnswer(text string) (int, error) {
	match := codexBoxedAnswer.FindStringSubmatch(text)
	if match == nil {
		match = codexFinalNumber.FindStringSubmatch(text)
	}
	if match != nil {
		if n, err := strconv.Atoi(match[1]); err == nil && n > 0 {
			return n, nil
		}
	}
	return 0, errors.New("未提取到有效正整数")
}

// 仅解析模型的最终输出，错误对象、推理过程和用量里的数字不能作为答案。
func readCodexCandyText(r io.Reader) (string, error) {
	const maxBytes = 4 << 20
	reader := bufio.NewReader(io.LimitReader(r, maxBytes+1))
	for {
		first, err := reader.Peek(1)
		if err != nil {
			return "", err
		}
		if !isJSONWhitespace(first[0]) {
			break
		}
		_, _ = reader.ReadByte()
	}
	if first, _ := reader.Peek(1); first[0] == '{' {
		body, err := io.ReadAll(reader)
		if err != nil {
			return "", err
		}
		if len(body) > maxBytes || !gjson.ValidBytes(body) {
			return "", errors.New("无效的 JSON 响应")
		}
		frame := gjson.ParseBytes(body)
		if err := codexCandyFailure(frame); err != nil {
			return "", err
		}
		return codexCandyCompletion(frame)
	}

	var text strings.Builder
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxBytes)
	var event string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			event = ""
			continue
		}
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			event = strings.TrimSpace(after)
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			return text.String(), nil
		}
		if !gjson.Valid(data) {
			return "", errors.New("无效的 SSE 数据")
		}
		frame := gjson.Parse(data)
		if err := codexCandyFailure(frame); err != nil {
			return "", err
		}
		kind := frame.Get("type").String()
		if kind == "" {
			kind = event
		}
		switch kind {
		case "error", "response.failed", "response.incomplete":
			return "", fmt.Errorf("上游事件 %s", kind)
		case "response.output_text.delta":
			text.WriteString(frame.Get("delta").Str)
		case "response.completed":
			// 完成帧可能包含完整答案，也可能只有 usage，避免重复拼接。
			if full, err := codexCandyCompletion(frame); err == nil && full != "" {
				return full, nil
			}
			return text.String(), nil
		default:
			text.WriteString(rawContentText([]byte(frame.Get("choices.0.delta.content").Raw)))
			if frame.Get("choices.0.finish_reason").String() == "stop" {
				return text.String(), nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	// SSE 中途断开时，推导中的最后一个数字并非可靠答案。
	return "", io.ErrUnexpectedEOF
}

func codexCandyFailure(frame gjson.Result) error {
	for _, obj := range []gjson.Result{frame, frame.Get("response")} {
		status := obj.Get("status").String()
		switch obj.Get("type").String() {
		case "error", "response.failed", "response.incomplete", "response.refusal.delta", "response.refusal.done":
			return errors.New("上游返回失败事件或拒答")
		}
		if obj.Get("error").Type != gjson.Null || obj.Get("incomplete_details").Type != gjson.Null ||
			status == "failed" || status == "incomplete" || status == "cancelled" || isCodexCapacityErrorCode(obj.Get("code").String()) {
			return errors.New("上游返回错误或未完成回答")
		}
	}
	if frame.Get("choices.0.message.refusal").Str != "" || frame.Get("choices.0.delta.refusal").Str != "" {
		return errors.New("上游拒答")
	}
	if finish := frame.Get("choices.0.finish_reason").String(); finish != "" && finish != "stop" {
		return fmt.Errorf("回答未正常完成: %s", finish)
	}
	return nil
}

func codexCandyCompletion(frame gjson.Result) (string, error) {
	if response := frame.Get("response"); response.IsObject() {
		frame = response
	}
	if status := frame.Get("status").Str; status == "in_progress" || status == "queued" {
		return "", errors.New("回答尚未完成")
	}
	if text := frame.Get("output_text"); text.Type == gjson.String {
		return text.Str, nil
	}
	return extractCompletionText([]byte(frame.Raw), false)
}
