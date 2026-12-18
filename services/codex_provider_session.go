package services

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/daodao97/xgo/xrequest"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const codexSessionRouteTTL = 24 * time.Hour

const codexProviderCompatibilityTTL = 24 * time.Hour

type codexSessionKey [sha256.Size]byte

type codexProviderCompatibilityKey [sha256.Size]byte

type codexSessionRouteState struct {
	providerName   string
	pendingCallIDs map[string]struct{}
	pendingCalls   bool
	updatedAt      time.Time
}

type codexSessionRequestContext struct {
	key                  codexSessionKey
	ownerProvider        string
	pendingCallIDs       map[string]struct{}
	pendingCalls         bool
	requestToolOutputIDs map[string]struct{}
	hasToolOutput        bool
	stickyProvider       string
}

type codexHistoryAttempt struct {
	sessionRequest *codexSessionRequestContext
	providerName   string
	cacheKey       string
	cutoverPlan    *codexProviderHistorySanitizePlan
	preSanitized   bool
	unknownOwner   bool
	inspectEmpty   bool
}

const codexSessionContextKey = "codex-provider-session-request"

func newCodexSessionRequestContext(body []byte, headers map[string]string) *codexSessionRequestContext {
	key, ok := codexSessionKeyFromRequest(body, headers)
	if !ok {
		return nil
	}
	outputIDs, hasOutput := codexRequestToolOutputIDs(body)
	return &codexSessionRequestContext{
		key:                  key,
		requestToolOutputIDs: outputIDs,
		hasToolOutput:        hasOutput,
	}
}

func codexSessionKeyFromRequest(body []byte, headers map[string]string) (codexSessionKey, bool) {
	if promptCacheKey := strings.TrimSpace(gjson.GetBytes(body, "prompt_cache_key").String()); promptCacheKey != "" {
		return sha256.Sum256([]byte("prompt_cache_key\x00" + promptCacheKey)), true
	}
	for _, headerName := range []string{"thread_id", "session_id"} {
		if value := strings.TrimSpace(headerValueCaseInsensitive(headers, headerName)); value != "" {
			return sha256.Sum256([]byte(headerName + "\x00" + value)), true
		}
	}
	return codexSessionKey{}, false
}

func headerValueCaseInsensitive(headers map[string]string, target string) string {
	for key, value := range headers {
		if strings.EqualFold(strings.TrimSpace(key), target) {
			return value
		}
	}
	return ""
}

// codexRequestToolOutputIDs 用 gjson 流式扫描（不建 interface{} 树），
// 每个 codex /responses 请求都会调用，避免全量反序列化的内存放大。
// 语义与 JSON 树版本等价：畸形 JSON、非 object 根、input 非数组都返回
// (空集合, false)；字段取值只在 JSON 类型为 string 时生效（gjsonStringField）。
func codexRequestToolOutputIDs(body []byte) (map[string]struct{}, bool) {
	result := make(map[string]struct{})
	if !gjson.ValidBytes(body) {
		return result, false
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return result, false
	}
	input := root.Get("input")
	if !input.IsArray() {
		return result, false
	}
	hasOutput := false
	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		itemType, _ := gjsonStringField(item, "type")
		if !isCodexToolOutputType(itemType) {
			return true
		}
		hasOutput = true
		if callID, ok := gjsonStringField(item, "call_id"); ok && callID != "" {
			result[callID] = struct{}{}
		}
		return true
	})
	return result, hasOutput
}

func isCodexToolCallType(itemType string) bool {
	itemType = strings.ToLower(strings.TrimSpace(itemType))
	return itemType == "function_call" || itemType == "custom_tool_call" ||
		(strings.HasSuffix(itemType, "_call") && !strings.HasSuffix(itemType, "_call_output"))
}

func isCodexToolOutputType(itemType string) bool {
	itemType = strings.ToLower(strings.TrimSpace(itemType))
	return itemType == "function_call_output" || itemType == "custom_tool_call_output" ||
		strings.HasSuffix(itemType, "_call_output")
}

func (prs *ProviderRelayService) attachCodexSessionRequest(c *gin.Context, kind, endpoint string, body []byte, headers map[string]string) *codexSessionRequestContext {
	if c == nil || kind != ProviderKindCodex || !isResponsesEndpoint(endpoint) {
		return nil
	}
	request := newCodexSessionRequestContext(body, headers)
	if request == nil {
		return nil
	}

	prs.codexSessionMu.Lock()
	state, ok := prs.codexSessionRoutes[request.key]
	if ok && time.Since(state.updatedAt) >= codexSessionRouteTTL {
		delete(prs.codexSessionRoutes, request.key)
		ok = false
	}
	if ok {
		request.ownerProvider = state.providerName
		request.pendingCalls = state.pendingCalls
		request.pendingCallIDs = cloneStringSet(state.pendingCallIDs)
	}
	prs.codexSessionMu.Unlock()

	c.Set(codexSessionContextKey, request)
	return request
}

func (request *codexSessionRequestContext) shouldContinueWithOwner() bool {
	if request == nil || request.ownerProvider == "" || !request.pendingCalls || !request.hasToolOutput {
		return false
	}
	if len(request.pendingCallIDs) == 0 {
		return true
	}
	for callID := range request.requestToolOutputIDs {
		if _, ok := request.pendingCallIDs[callID]; ok {
			return true
		}
	}
	return false
}

func codexSessionRequestFromContext(c *gin.Context) *codexSessionRequestContext {
	if c == nil {
		return nil
	}
	value, ok := c.Get(codexSessionContextKey)
	if !ok {
		return nil
	}
	request, _ := value.(*codexSessionRequestContext)
	return request
}

func cloneStringSet(source map[string]struct{}) map[string]struct{} {
	if len(source) == 0 {
		return nil
	}
	result := make(map[string]struct{}, len(source))
	for value := range source {
		result[value] = struct{}{}
	}
	return result
}

func newCodexProviderCompatibilityKey(providerName, targetURL string) codexProviderCompatibilityKey {
	return sha256.Sum256([]byte(providerName + "\x00" + targetURL))
}

func (prs *ProviderRelayService) codexProviderRejectsInputNamespace(key codexProviderCompatibilityKey) bool {
	prs.codexCompatibilityMu.Lock()
	defer prs.codexCompatibilityMu.Unlock()
	markedAt, ok := prs.codexInputNamespace[key]
	if !ok {
		return false
	}
	if time.Since(markedAt) >= codexProviderCompatibilityTTL {
		delete(prs.codexInputNamespace, key)
		return false
	}
	prs.codexInputNamespace[key] = time.Now()
	return true
}

func (prs *ProviderRelayService) rememberCodexProviderRejectsInputNamespace(key codexProviderCompatibilityKey) {
	prs.codexCompatibilityMu.Lock()
	defer prs.codexCompatibilityMu.Unlock()
	if prs.codexInputNamespace == nil {
		prs.codexInputNamespace = make(map[codexProviderCompatibilityKey]time.Time)
	}
	now := time.Now()
	if len(prs.codexInputNamespace) >= codexHistorySanitizeCacheMax {
		for cachedKey, markedAt := range prs.codexInputNamespace {
			if now.Sub(markedAt) >= codexProviderCompatibilityTTL {
				delete(prs.codexInputNamespace, cachedKey)
			}
		}
		if len(prs.codexInputNamespace) >= codexHistorySanitizeCacheMax {
			for cachedKey := range prs.codexInputNamespace {
				delete(prs.codexInputNamespace, cachedKey)
				break
			}
		}
	}
	prs.codexInputNamespace[key] = now
}

// 仅从已经通过配置、模型、入口与黑名单筛选的 active 中选择，避免把失效属主加回候选列表。
func (prs *ProviderRelayService) preferCodexStickyProvider(request *codexSessionRequestContext, active []Provider) []Provider {
	if request == nil || request.ownerProvider == "" || len(active) == 0 {
		return active
	}
	request.stickyProvider = ""
	topLevel := max(1, active[0].Level)
	ownerIndex := -1
	for i, provider := range active {
		topLevel = min(topLevel, max(1, provider.Level))
		if provider.Name == request.ownerProvider {
			ownerIndex = i
		}
	}
	if ownerIndex < 0 {
		return active
	}
	owner := active[ownerIndex]
	if prs.blacklistService != nil {
		if blacklisted, _ := prs.blacklistService.IsBlacklisted(ProviderKindCodex, owner.Name); blacklisted {
			return append(active[:ownerIndex:ownerIndex], active[ownerIndex+1:]...)
		}
	}
	// 只有挂起的工具调用可以跨级续传。普通轮次在主力恢复后自动回切。
	if request.shouldContinueWithOwner() {
		owner.Level = topLevel
	} else if max(1, owner.Level) != topLevel {
		return active
	}

	request.stickyProvider = owner.Name
	ordered := make([]Provider, 0, len(active))
	ordered = append(ordered, owner)
	ordered = append(ordered, active[:ownerIndex]...)
	return append(ordered, active[ownerIndex+1:]...)
}

func (prs *ProviderRelayService) prepareCodexHistoryAttempt(
	c *gin.Context,
	providerName string,
	headers map[string]string,
	body []byte,
) ([]byte, map[string]string, *codexHistoryAttempt) {
	request := codexSessionRequestFromContext(c)
	attempt := &codexHistoryAttempt{
		sessionRequest: request,
		providerName:   providerName,
		cacheKey:       codexHistorySanitizeCacheKey(providerName, body),
		unknownOwner:   request != nil && request.ownerProvider == "",
	}
	if request == nil || request.ownerProvider == "" || request.ownerProvider == providerName {
		return prs.applyCachedCodexHistoryPlan(providerName, body, headers, attempt)
	}

	plan, err := buildCodexProviderHistorySanitizePlan(body)
	if err != nil {
		fmt.Printf("[WARN] Provider %s Codex 切换历史检查失败，继续使用原请求: %v\n", providerName, err)
		return body, headers, attempt
	}
	sanitizedBody, stats, err := sanitizeCodexProviderBoundHistoryWithPlan(body, plan)
	if err != nil {
		fmt.Printf("[WARN] Provider %s Codex 切换历史清理失败，继续使用原请求: %v\n", providerName, err)
		return body, headers, attempt
	}
	sanitizedHeaders, removedHeaders := sanitizeCodexProviderBoundHeaders(headers)
	attempt.cutoverPlan = plan
	attempt.preSanitized = true
	logCodexHistorySanitize(providerName, "provider_switch", "", stats, removedHeaders)
	return sanitizedBody, sanitizedHeaders, attempt
}

func (prs *ProviderRelayService) applyCachedCodexHistoryPlan(
	providerName string,
	body []byte,
	headers map[string]string,
	attempt *codexHistoryAttempt,
) ([]byte, map[string]string, *codexHistoryAttempt) {
	cachedPlan, ok := prs.cachedCodexHistorySanitizePlan(attempt.cacheKey)
	if !ok {
		return body, headers, attempt
	}
	sanitizedBody, stats, err := sanitizeCodexProviderBoundHistoryWithPlan(body, cachedPlan)
	if err != nil {
		fmt.Printf("[WARN] Provider %s Codex 已缓存历史清理失败，继续使用原请求: %v\n", providerName, err)
		return body, headers, attempt
	}
	sanitizedHeaders, removedHeaders := sanitizeCodexProviderBoundHeaders(headers)
	attempt.preSanitized = true
	logCodexHistorySanitize(providerName, "cached", "", stats, removedHeaders)
	return sanitizedBody, sanitizedHeaders, attempt
}

type codexResponseObservation struct {
	chat             bool
	skipClampedCheck bool
	clampedReasoning bool
	clampedTokens    int
	jsonPayloads     int
	outputEvents     int
	terminal         bool
	failed           bool
	toolCallSeen     bool
	toolCallIDs      map[string]struct{}
	committed        bool
	onSuccess        func()
}

func (observation *codexResponseObservation) Hook() xrequest.ResponseHook {
	return func(data []byte) (bool, []byte) {
		if payload, ok := codexSSEDataPayload(data); ok {
			// Chat 的普通增量帧不参与 Responses 会话分析，只检查用量和错误。
			if !observation.chat || bytes.Contains(payload, []byte(`"usage"`)) || bytes.Contains(payload, []byte(`"error"`)) {
				observation.observePayload(payload)
			}
		}
		return true, data
	}
}

func (observation *codexResponseObservation) observePayload(payload []byte) {
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) || !gjson.ValidBytes(payload) {
		return
	}
	observation.jsonPayloads++
	if !observation.skipClampedCheck && !observation.clampedReasoning && bytes.Contains(payload, []byte(`"attribution"`)) {
		observation.clampedTokens = codexClampedAttributionTokens(payload)
		observation.clampedReasoning = observation.clampedTokens > 0
	}
	if observation.chat {
		if gjson.GetBytes(payload, "error").Type != gjson.Null {
			observation.failed = true
		}
		return
	}
	eventType := gjson.GetBytes(payload, "type").String()
	status := gjson.GetBytes(payload, "response.status").String()
	if status == "" {
		status = gjson.GetBytes(payload, "status").String()
	}
	if eventType == "error" || eventType == "response.failed" || status == "failed" {
		observation.failed = true
		observation.terminal = true
	}
	if eventType == "response.completed" || eventType == "response.incomplete" || status == "completed" || status == "incomplete" {
		observation.terminal = true
	}
	if codexPayloadHasOutput(payload) {
		observation.outputEvents++
	}

	for _, path := range []string{"item", "response.output", "output"} {
		value := gjson.GetBytes(payload, path)
		if !value.Exists() {
			continue
		}
		if value.IsArray() {
			for _, item := range value.Array() {
				observation.observeOutputItem(item)
			}
		} else {
			observation.observeOutputItem(value)
		}
	}
	if observation.terminal {
		observation.commitIfSuccessful()
	}
}

func (observation *codexResponseObservation) observeOutputItem(item gjson.Result) {
	if !isCodexToolCallType(item.Get("type").String()) {
		return
	}
	observation.toolCallSeen = true
	if observation.toolCallIDs == nil {
		observation.toolCallIDs = make(map[string]struct{})
	}
	if callID := strings.TrimSpace(item.Get("call_id").String()); callID != "" {
		observation.toolCallIDs[callID] = struct{}{}
	}
}

func (observation *codexResponseObservation) isSuccessful() bool {
	return observation != nil && !observation.failed && observation.jsonPayloads > 0 &&
		(observation.terminal || observation.outputEvents > 0 || observation.toolCallSeen)
}

func (observation *codexResponseObservation) commitIfSuccessful() {
	if observation == nil || observation.committed || observation.onSuccess == nil || !observation.isSuccessful() {
		return
	}
	observation.committed = true
	observation.onSuccess()
}

func (prs *ProviderRelayService) commitCodexSessionAttempt(attempt *codexHistoryAttempt, observation *codexResponseObservation) {
	if attempt == nil || !observation.isSuccessful() {
		return
	}
	if attempt.cutoverPlan != nil {
		prs.rememberCodexHistorySanitize(attempt.cacheKey, attempt.cutoverPlan)
	}
	request := attempt.sessionRequest
	if request == nil {
		return
	}

	prs.codexSessionMu.Lock()
	if prs.codexSessionRoutes == nil {
		prs.codexSessionRoutes = make(map[codexSessionKey]codexSessionRouteState)
	}
	if len(prs.codexSessionRoutes) >= codexHistorySanitizeCacheMax {
		prs.pruneCodexSessionRoutesLocked(time.Now())
	}
	pendingCallIDs := make(map[string]struct{})
	pendingUnknownCall := false
	current, hasCurrent := prs.codexSessionRoutes[request.key]
	if hasCurrent && request.ownerProvider == "" && current.providerName != attempt.providerName {
		prs.codexSessionMu.Unlock()
		return
	}
	if hasCurrent && request.ownerProvider != "" &&
		current.providerName != request.ownerProvider && current.providerName != attempt.providerName {
		prs.codexSessionMu.Unlock()
		return
	}
	if hasCurrent && attempt.providerName == request.ownerProvider && current.providerName != attempt.providerName {
		prs.codexSessionMu.Unlock()
		return
	}
	if hasCurrent && current.providerName == attempt.providerName {
		for callID := range current.pendingCallIDs {
			pendingCallIDs[callID] = struct{}{}
		}
		pendingUnknownCall = current.pendingCalls && len(current.pendingCallIDs) == 0
	} else {
		for callID := range request.pendingCallIDs {
			pendingCallIDs[callID] = struct{}{}
		}
		pendingUnknownCall = request.pendingCalls && len(request.pendingCallIDs) == 0
	}
	if request.hasToolOutput {
		pendingUnknownCall = false
	}
	for callID := range request.requestToolOutputIDs {
		delete(pendingCallIDs, callID)
	}
	for callID := range observation.toolCallIDs {
		pendingCallIDs[callID] = struct{}{}
	}
	if observation.toolCallSeen && len(observation.toolCallIDs) == 0 {
		pendingUnknownCall = true
	}
	prs.codexSessionRoutes[request.key] = codexSessionRouteState{
		providerName:   attempt.providerName,
		pendingCallIDs: pendingCallIDs,
		pendingCalls:   pendingUnknownCall || len(pendingCallIDs) > 0,
		updatedAt:      time.Now(),
	}
	prs.codexSessionMu.Unlock()
}

func (prs *ProviderRelayService) pruneCodexSessionRoutesLocked(now time.Time) {
	for key, state := range prs.codexSessionRoutes {
		if now.Sub(state.updatedAt) >= codexSessionRouteTTL {
			delete(prs.codexSessionRoutes, key)
		}
	}
	if len(prs.codexSessionRoutes) < codexHistorySanitizeCacheMax {
		return
	}
	var oldestKey codexSessionKey
	var oldestTime time.Time
	for key, state := range prs.codexSessionRoutes {
		if oldestTime.IsZero() || state.updatedAt.Before(oldestTime) {
			oldestKey = key
			oldestTime = state.updatedAt
		}
	}
	delete(prs.codexSessionRoutes, oldestKey)
}
