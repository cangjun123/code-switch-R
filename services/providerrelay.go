package services

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/daodao97/xgo/xdb"
	"github.com/daodao97/xgo/xrequest"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// LastUsedProvider 最后使用的供应商信息
// @author sm
type LastUsedProvider struct {
	Platform     string `json:"platform"`      // claude/codex/gemini
	ProviderName string `json:"provider_name"` // 供应商名称
	UpdatedAt    int64  `json:"updated_at"`    // 更新时间（毫秒）
}

type ProviderRelayService struct {
	providerService      *ProviderService
	geminiService        *GeminiService
	codexRelayKeys       *CodexRelayKeyService
	relayQuota           *RelayQuotaService
	blacklistService     *BlacklistService
	notificationService  *NotificationService
	appSettings          *AppSettingsService // 应用设置服务（用于获取轮询开关状态）
	httpClient           *http.Client
	server               *http.Server
	addr                 string
	lastUsed             map[string]*LastUsedProvider // 各平台最后使用的供应商
	lastUsedMu           sync.RWMutex                 // 保护 lastUsed 的锁
	rrMu                 sync.Mutex                   // 轮询状态锁
	rrLastStart          map[string]string            // 轮询状态：key="platform:level" → value=上次起始 Provider Name
	codexHistoryMu       sync.Mutex
	codexHistorySanitize map[string]codexHistorySanitizeCacheEntry
	codexSessionMu       sync.Mutex
	codexSessionRoutes   map[codexSessionKey]codexSessionRouteState
	codexCompatibilityMu sync.Mutex
	codexInputNamespace  map[codexProviderCompatibilityKey]time.Time
	concurrencyLimiter   atomic.Pointer[ProviderConcurrencyLimiter]
}

// errClientAbort 表示客户端中断连接，不应计入 provider 失败次数
var errClientAbort = errors.New("client aborted, skip failure count")

// errResponseTooLargeToBuffer 表示 Codex 响应超过降智检测缓冲上限，跳过检测直接返回已缓冲内容
var errResponseTooLargeToBuffer = errors.New("codex response too large to buffer for degradation check")

// errStreamTruncated 表示上游 SSE 流在收到数据事件后未出现终止事件（response.completed 等）即结束。
// 响应已透传给客户端、无法重发（ok=true 携带），但应记为 provider 失败，
// 让客户端（codex CLI 报 stream disconnected 自行重试）时 relay 路由到其他 provider。
var errStreamTruncated = errors.New("codex stream ended without terminal event (truncated)")

// codexStreamLacksTerminalEvent 判断 codex /responses 流式响应是否截断：
// 收到过 JSON 数据事件（jsonPayloads > 0）但 EOF 时始终未见终止事件（terminal == false）。
// 仅检查 codex /responses（排除 count_tokens——其响应无 status 字段，必然无终止事件）。
// 非流式 JSON 不检测（规避部分 provider 省略 status 字段的误报）；
// 未挂 observation hook 的路径（如协议转换）jsonPayloads == 0，自动放行（fail-open）。
func codexStreamLacksTerminalEvent(observation *codexResponseObservation, kind, endpoint string, streamed bool) bool {
	if !streamed || kind != ProviderKindCodex {
		return false
	}
	if !isResponsesEndpoint(endpoint) || strings.HasSuffix(endpoint, "/count_tokens") {
		return false
	}
	if observation == nil || observation.terminal || observation.jsonPayloads == 0 {
		return false
	}
	return true
}

type codexModelSubstitutedError struct {
	RequestedModel string
	ResponseModel  string
	LimitName      string
	StatusCode     int
}

func (err *codexModelSubstitutedError) Error() string {
	return fmt.Sprintf("codex model substituted: requested=%q response=%q limit_name=%q", err.RequestedModel, err.ResponseModel, err.LimitName)
}

func codexModelBaseName(name string) string {
	return strings.ToLower(strings.TrimSpace(name[strings.LastIndexByte(name, '/')+1:]))
}

func isCodexReserveLimit(name string) bool {
	switch codexModelBaseName(name) {
	case "luna_reserve", "gpt-reserve":
		return true
	}
	return false
}

func isCodexSilentModelDowngrade(effectiveModel, responseModel, limitName string) bool {
	requested := codexModelBaseName(effectiveModel)
	if requested == "" {
		return false
	}
	if !strings.Contains(requested, "luna") && !strings.Contains(requested, "reserve") && isCodexReserveLimit(limitName) {
		return true
	}
	actual := codexModelBaseName(responseModel)
	if actual == "" {
		return false
	}
	switch {
	case strings.Contains(requested, "astra"):
		return !strings.Contains(actual, "astra")
	case strings.Contains(requested, "sol"):
		return !strings.Contains(actual, "sol") && !strings.Contains(actual, "astra")
	case strings.Contains(requested, "terra"):
		return strings.Contains(actual, "luna") || strings.Contains(actual, "mini")
	case strings.HasPrefix(requested, "gpt-") && !strings.Contains(requested, "luna") && !strings.Contains(requested, "mini"):
		return strings.Contains(actual, "luna") || strings.Contains(actual, "-mini")
	}
	return false
}

// SSE 中模型与限流池可能分属不同元数据帧。保留上次看到的值，优先记录命中的备用池。
func (m *codexModelSubstitutedError) inspect(payload []byte) bool {
	if m.RequestedModel == "" {
		return false
	}
	for _, path := range []string{"response.model", "model"} {
		value := gjson.GetBytes(payload, path)
		if value.Type == gjson.String && strings.TrimSpace(value.Str) != "" {
			m.ResponseModel = strings.TrimSpace(value.Str)
			break
		}
	}
	for _, path := range []string{"rate_limits", "response.rate_limits"} {
		for _, limit := range gjson.GetBytes(payload, path).Array() {
			value := limit.Get("limit_name")
			if value.Type != gjson.String || value.Str == "" {
				continue
			}
			if m.LimitName == "" || isCodexReserveLimit(value.Str) {
				m.LimitName = value.Str
			}
		}
	}
	return isCodexSilentModelDowngrade(m.RequestedModel, m.ResponseModel, m.LimitName)
}

func recordCodexPreflightFailure(log *ReqeustLog, err error) bool {
	var subErr *codexModelSubstitutedError
	var capacityErr *codexProviderCapacityError
	switch {
	case errors.As(err, &subErr):
		log.IsDegraded = true
		log.ResponseModel = subErr.ResponseModel
		log.HttpCode = subErr.StatusCode
	case errors.As(err, &capacityErr):
		log.HttpCode = capacityErr.StatusCode
	default:
		return false
	}
	setRequestLogError(log, err.Error())
	return true
}

type upstreamHTTPStatusError struct {
	status  int
	message string
}

func (err *upstreamHTTPStatusError) Error() string {
	if err.message == "" {
		return fmt.Sprintf("upstream status %d", err.status)
	}
	return fmt.Sprintf("upstream status %d: %s", err.status, err.message)
}

func shouldSkipProviderRetry(err error) bool {
	var capacityErr *codexProviderCapacityError
	var subErr *codexModelSubstitutedError
	var statusErr *upstreamHTTPStatusError
	return errors.As(err, &capacityErr) || errors.As(err, &subErr) ||
		(errors.As(err, &statusErr) && statusErr.status == http.StatusTooManyRequests)
}

type codexProviderCapacityError struct {
	Code       string
	Message    string
	StatusCode int
}

func (err *codexProviderCapacityError) Error() string {
	if err == nil {
		return "codex provider capacity error"
	}
	message := sanitizeCodexCapacityLogMessage(err.Message)
	if message == "" {
		return fmt.Sprintf("codex provider capacity error (%s)", err.Code)
	}
	return fmt.Sprintf("codex provider capacity error (%s): %s", err.Code, message)
}

const (
	codexDegradationMaxBufferBytes = 16 * 1024 * 1024
	codexDegradationResendInterval = 300 * time.Millisecond
	codexHistoryPreflightMaxBytes  = 1024 * 1024
	codexErrorBodyMaxBytes         = 64 * 1024
	codexPreflightReadChunkBytes   = 16 * 1024
	codexHistorySanitizeCacheMax   = 4096
	codexHistorySanitizeCacheTTL   = 24 * time.Hour
)

var codexResponsePreflightTimeout = 2 * time.Second

func isClientAbortError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errClientAbort) || errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) {
		return true
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return true
	}

	msg := strings.ToLower(err.Error())
	abortMarkers := []string{
		"context canceled",
		"request canceled",
		"client disconnected",
		"broken pipe",
		"connection reset by peer",
	}
	for _, marker := range abortMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func clientIPFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}

	remoteAddr := strings.TrimSpace(r.RemoteAddr)
	if remoteAddr == "" {
		return ""
	}

	host := remoteAddr
	if parsedHost, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = parsedHost
	}

	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

func markFirstTokenDuration(requestLog *ReqeustLog, start time.Time) {
	if requestLog == nil || requestLog.FirstTokenDurationSec > 0 {
		return
	}
	requestLog.FirstTokenDurationSec = time.Since(start).Seconds()
	// 首 token 落定后同步到活动请求追踪器，让日志页的处理中行实时显示首 token 耗时。
	// ActiveRequestID 为 0（未注册活动请求）时 Update 是 no-op，安全。
	defaultActiveRequestTracker.Update(requestLog.ActiveRequestID, requestLog)
	requestLog.trace.markOnce("first_client_write")
}

func NewProviderRelayService(providerService *ProviderService, geminiService *GeminiService, codexRelayKeys *CodexRelayKeyService, blacklistService *BlacklistService, notificationService *NotificationService, appSettings *AppSettingsService, addr string, quotaServices ...*RelayQuotaService) *ProviderRelayService {
	if addr == "" {
		addr = DefaultRelayBindAddr
	}
	if codexRelayKeys == nil {
		codexRelayKeys = NewCodexRelayKeyService()
	}
	quotaService := NewRelayQuotaService()
	if len(quotaServices) > 0 && quotaServices[0] != nil {
		quotaService = quotaServices[0]
	}
	// 异步结算 worker 通过 keyID 反查 relay key；注册进程级 key 服务。
	globalCodexRelayKeys = codexRelayKeys

	// 【修复】数据库初始化已移至 main.go 的 InitDatabase()
	// 此处不再调用 xdb.Inits()、ensureRequestLogTable()、ensureBlacklistTables()

	svc := &ProviderRelayService{
		providerService:     providerService,
		geminiService:       geminiService,
		codexRelayKeys:      codexRelayKeys,
		relayQuota:          quotaService,
		blacklistService:    blacklistService,
		notificationService: notificationService,
		appSettings:         appSettings,
		httpClient:          newRelayHTTPClient(),
		addr:                addr,
		lastUsed: map[string]*LastUsedProvider{
			"claude": nil,
			"codex":  nil,
			"gemini": nil,
		},
		rrLastStart:          make(map[string]string),
		codexHistorySanitize: make(map[string]codexHistorySanitizeCacheEntry),
		codexSessionRoutes:   make(map[codexSessionKey]codexSessionRouteState),
		codexInputNamespace:  make(map[codexProviderCompatibilityKey]time.Time),
	}
	svc.concurrencyLimiter.Store(NewProviderConcurrencyLimiter())
	return svc
}

func (prs *ProviderRelayService) SetRelayQuotaService(service *RelayQuotaService) {
	if prs != nil && service != nil {
		prs.relayQuota = service
	}
}

func newRelayAttemptID() string {
	return uuid.NewString()
}

func newRelayHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          200,
		MaxIdleConnsPerHost:   50,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	return &http.Client{Transport: transport}
}

// setLastUsedProvider 记录最后使用的供应商
// @author sm
func (prs *ProviderRelayService) setLastUsedProvider(platform, providerName string) {
	prs.lastUsedMu.Lock()
	defer prs.lastUsedMu.Unlock()
	prs.lastUsed[platform] = &LastUsedProvider{
		Platform:     platform,
		ProviderName: providerName,
		UpdatedAt:    time.Now().UnixMilli(),
	}
}

// GetLastUsedProvider 获取指定平台最后使用的供应商
// @author sm
func (prs *ProviderRelayService) GetLastUsedProvider(platform string) *LastUsedProvider {
	prs.lastUsedMu.RLock()
	defer prs.lastUsedMu.RUnlock()
	return prs.lastUsed[platform]
}

// GetAllLastUsedProviders 获取所有平台最后使用的供应商
// @author sm
func (prs *ProviderRelayService) GetAllLastUsedProviders() map[string]*LastUsedProvider {
	prs.lastUsedMu.RLock()
	defer prs.lastUsedMu.RUnlock()
	result := make(map[string]*LastUsedProvider)
	for k, v := range prs.lastUsed {
		result[k] = v
	}
	return result
}

// isRoundRobinSettingEnabled 检查轮询设置是否启用（纯读取 AppSettings，不受 Fixed Mode 影响）
// 用于在 Fixed Mode 分支内也支持轮询排序
func (prs *ProviderRelayService) isRoundRobinSettingEnabled() bool {
	if prs.appSettings == nil {
		return false
	}
	settings, err := prs.appSettings.GetAppSettings()
	if err != nil {
		return false
	}
	return settings.EnableRoundRobin
}

// isRoundRobinEnabled 检查轮询功能是否启用（仅在降级模式下使用）
// 条件：1. 应用设置开关启用 2. 拉黑模式关闭（Fixed Mode 走单独分支处理轮询）
func (prs *ProviderRelayService) isRoundRobinEnabled() bool {
	// Fixed Mode 分支内有独立的轮询处理逻辑，此处返回 false 走降级模式
	if prs.blacklistService.ShouldUseFixedMode() {
		return false
	}
	return prs.isRoundRobinSettingEnabled()
}

// roundRobinOrder 对同 Level 的 providers 进行轮询排序
// 算法：基于 name 追踪，将上次起始 provider 移到末尾，实现轮询效果
// 参数：
//   - platform: 平台标识（claude/codex/gemini/custom:xxx）
//   - level: 当前 Level
//   - providers: 同 Level 的 providers 列表（已过滤、按用户排序）
//
// 返回：轮询排序后的 providers 列表（新切片，不修改原切片）
func (prs *ProviderRelayService) roundRobinOrder(platform string, level int, providers []Provider) []Provider {
	if len(providers) <= 1 {
		return providers
	}

	// 构建 key: "platform:level"
	key := fmt.Sprintf("%s:%d", platform, level)

	prs.rrMu.Lock()
	defer prs.rrMu.Unlock()

	lastStart := prs.rrLastStart[key]

	// 记录本次起始 provider 名称（更新状态）
	prs.rrLastStart[key] = providers[0].Name

	// 如果没有历史记录，返回原顺序
	if lastStart == "" {
		return providers
	}

	// 查找上次起始 provider 在当前列表中的位置
	lastIdx := -1
	for i, p := range providers {
		if p.Name == lastStart {
			lastIdx = i
			break
		}
	}

	// 上次起始 provider 不在当前列表（可能被禁用/黑名单），返回原顺序
	if lastIdx == -1 {
		return providers
	}

	// 构建轮询顺序：从 lastIdx+1 开始，环形遍历
	result := make([]Provider, len(providers))
	for i := 0; i < len(providers); i++ {
		idx := (lastIdx + 1 + i) % len(providers)
		result[i] = providers[idx]
	}

	// 更新本次起始 provider 名称
	prs.rrLastStart[key] = result[0].Name

	return result
}

// roundRobinOrderGemini 对 Gemini providers 进行轮询排序（复用相同逻辑）
func (prs *ProviderRelayService) roundRobinOrderGemini(level int, providers []GeminiProvider) []GeminiProvider {
	if len(providers) <= 1 {
		return providers
	}

	// 构建 key: "gemini:level"
	key := fmt.Sprintf("gemini:%d", level)

	prs.rrMu.Lock()
	defer prs.rrMu.Unlock()

	lastStart := prs.rrLastStart[key]

	// 记录本次起始 provider 名称
	prs.rrLastStart[key] = providers[0].Name

	// 如果没有历史记录，返回原顺序
	if lastStart == "" {
		return providers
	}

	// 查找上次起始 provider 在当前列表中的位置
	lastIdx := -1
	for i, p := range providers {
		if p.Name == lastStart {
			lastIdx = i
			break
		}
	}

	// 上次起始 provider 不在当前列表，返回原顺序
	if lastIdx == -1 {
		return providers
	}

	// 构建轮询顺序
	result := make([]GeminiProvider, len(providers))
	for i := 0; i < len(providers); i++ {
		idx := (lastIdx + 1 + i) % len(providers)
		result[i] = providers[idx]
	}

	// 更新本次起始 provider 名称
	prs.rrLastStart[key] = result[0].Name

	return result
}

func (prs *ProviderRelayService) Start() error {
	// 启动前验证配置
	if warnings := prs.validateConfig(); len(warnings) > 0 {
		fmt.Println("======== Provider 配置验证警告 ========")
		for _, warn := range warnings {
			fmt.Printf("⚠️  %s\n", warn)
		}
		fmt.Println("========================================")
	}

	router := gin.Default()
	prs.registerRoutes(router)

	prs.server = &http.Server{
		Addr:    prs.addr,
		Handler: router,
	}

	fmt.Printf("provider relay server listening on %s\n", prs.addr)

	go func() {
		if err := prs.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Printf("provider relay server error: %v\n", err)
		}
	}()
	return nil
}

// validateConfig 验证所有 provider 的配置
// 返回警告列表（非阻塞性错误）
func (prs *ProviderRelayService) validateConfig() []string {
	warnings := make([]string, 0)

	for _, kind := range []string{ProviderKindClaude, ProviderKindCodex, ProviderKindGPTImage} {
		providers, err := prs.providerService.LoadProviders(kind)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("[%s] 加载配置失败: %v", kind, err))
			continue
		}

		enabledCount := 0
		for _, p := range providers {
			if !p.Enabled {
				continue
			}
			enabledCount++

			// 验证每个启用的 provider
			if errs := p.ValidateConfiguration(); len(errs) > 0 {
				for _, errMsg := range errs {
					warnings = append(warnings, fmt.Sprintf("[%s/%s] %s", kind, p.Name, errMsg))
				}
			}

			// 检查是否配置了模型白名单或映射
			if (p.SupportedModels == nil || len(p.SupportedModels) == 0) &&
				(p.ModelMapping == nil || len(p.ModelMapping) == 0) {
				warnings = append(warnings, fmt.Sprintf(
					"[%s/%s] 未配置 supportedModels 或 modelMapping，将假设支持所有模型（可能导致降级失败）",
					kind, p.Name))
			}

			// 检查是否只配置了映射但没有白名单
			if len(p.ModelMapping) > 0 && len(p.SupportedModels) == 0 {
				warnings = append(warnings, fmt.Sprintf(
					"[%s/%s] 配置了 modelMapping 但未配置 supportedModels，映射目标将不做校验，请确认目标模型在供应商处可用",
					kind, p.Name))
			}
		}

		if enabledCount == 0 {
			warnings = append(warnings, fmt.Sprintf("[%s] 没有启用的 provider", kind))
		}
	}

	return warnings
}

func (prs *ProviderRelayService) Stop() error {
	if prs.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return prs.server.Shutdown(ctx)
}

func (prs *ProviderRelayService) Addr() string {
	return prs.addr
}

func (prs *ProviderRelayService) registerRoutes(router gin.IRouter) {
	claudeAuth := prs.claudeRelayAuthMiddleware()
	codexAuth := prs.codexRelayAuthMiddleware()
	codexQuota := prs.codexQuotaMiddleware()
	codexTrace := prs.codexTraceMiddleware()

	router.POST("/v1/messages", claudeAuth, prs.proxyHandler("claude", "/v1/messages"))
	router.POST("/v1/messages/count_tokens", claudeAuth, prs.proxyHandler("claude", "/v1/messages/count_tokens"))
	// responses 路由双形式：官方 Codex CLI 请求不带 /v1（base_url 直指根），
	// 但用户习惯把 base_url 配成 .../v1，客户端会请求 /v1/responses。两种都收。
	router.POST("/responses", codexTrace, codexAuth, codexQuota, prs.proxyHandler("codex", "/responses"))
	router.POST("/v1/responses", codexTrace, codexAuth, codexQuota, prs.proxyHandler("codex", "/responses"))
	router.OPTIONS("/v1/chat/completions", prs.openAIChatCompletionsOptionsHandler())
	router.POST("/v1/chat/completions", prs.openAIChatCompletionsCORSMiddleware(), codexTrace, codexAuth, codexQuota, prs.proxyHandler("codex", "/v1/chat/completions"))
	// chat/completions 不带 v1 的兜底路由（少数客户端直接请求 /chat/completions）
	router.POST("/chat/completions", prs.openAIChatCompletionsCORSMiddleware(), codexTrace, codexAuth, codexQuota, prs.proxyHandler("codex", "/v1/chat/completions"))
	router.OPTIONS("/v1/quota", prs.codexQuotaOptionsHandler())
	router.GET("/v1/quota", prs.codexQuotaCORSMiddleware(), codexAuth, prs.codexQuotaStatusHandler())
	router.OPTIONS("/v1/images/generations", prs.openAIImagesOptionsHandler())
	router.OPTIONS("/v1/images/edits", prs.openAIImagesOptionsHandler())
	imageKeyGuard := prs.relayKeyProviderKindGuard(ProviderKindGPTImage)
	router.POST("/v1/images/generations", prs.openAIImagesCORSMiddleware(), codexAuth, imageKeyGuard, prs.openAIImagesProxyHandler("/v1/images/generations"))
	router.POST("/v1/images/edits", prs.openAIImagesCORSMiddleware(), codexAuth, imageKeyGuard, prs.openAIImagesProxyHandler("/v1/images/edits"))

	// /v1/models 端点（OpenAI-compatible API）
	// 支持 Claude 和 Codex 平台
	router.GET("/v1/models", codexAuth, prs.modelsHandler("claude"))

	// Gemini API 端点（使用专门的路径前缀避免与 Claude 冲突）
	// 与 Claude/Codex 一致强制 relay key 认证（Antigravity CLI 通过 x-goog-api-key 头或 ?key= 携带）
	geminiAuth := prs.geminiRelayAuthMiddleware()
	geminiKeyGuard := prs.relayKeyProviderKindGuard(ProviderKindGemini)
	router.POST("/gemini/v1beta/*any", geminiAuth, geminiKeyGuard, prs.geminiProxyHandler("/v1beta"))
	router.POST("/gemini/v1/*any", geminiAuth, geminiKeyGuard, prs.geminiProxyHandler("/v1"))
	// 模型列表端点（客户端启动探测 / 运维验证用）
	router.GET("/gemini/v1beta/models", geminiAuth, geminiKeyGuard, prs.geminiModelsHandler("/v1beta"))
	router.GET("/gemini/v1/models", geminiAuth, geminiKeyGuard, prs.geminiModelsHandler("/v1"))

	// 自定义 CLI 工具端点（路由格式: /custom/:toolId/v1/messages）
	// toolId 用于区分不同的 CLI 工具，对应 provider kind 为 "custom:{toolId}"
	router.POST("/custom/:toolId/v1/messages", prs.customCliProxyHandler())

	// 自定义 CLI 工具的 /v1/models 端点
	router.GET("/custom/:toolId/v1/models", prs.customModelsHandler())
}

func (prs *ProviderRelayService) codexQuotaOptionsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		applyCodexQuotaCORS(c)
		c.Status(http.StatusNoContent)
	}
}

func (prs *ProviderRelayService) codexQuotaCORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		applyCodexQuotaCORS(c)
		c.Next()
	}
}

func applyCodexQuotaCORS(c *gin.Context) {
	origin := strings.TrimSpace(c.GetHeader("Origin"))
	if origin == "" {
		origin = "*"
	}
	c.Header("Access-Control-Allow-Origin", origin)
	c.Header("Access-Control-Allow-Headers", "Authorization, Accept, Cache-Control, X-Code-Switch-Key, X-API-Key")
	c.Header("Access-Control-Allow-Methods", "GET, OPTIONS")
	c.Header("Access-Control-Max-Age", "86400")
	if origin != "*" {
		c.Header("Vary", "Origin")
	}
}

func (prs *ProviderRelayService) openAIChatCompletionsOptionsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		applyOpenAIChatCompletionsCORS(c)
		c.Status(http.StatusNoContent)
	}
}

func (prs *ProviderRelayService) openAIChatCompletionsCORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		applyOpenAIChatCompletionsCORS(c)
		c.Next()
	}
}

func applyOpenAIChatCompletionsCORS(c *gin.Context) {
	origin := strings.TrimSpace(c.GetHeader("Origin"))
	if origin == "" {
		origin = "*"
	}

	c.Header("Access-Control-Allow-Origin", origin)
	c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Cache-Control, X-Code-Switch-Key, X-API-Key, X-Requested-With")
	c.Header("Access-Control-Allow-Methods", "POST, OPTIONS")
	c.Header("Access-Control-Max-Age", "86400")
	if origin != "*" {
		c.Header("Vary", "Origin")
	}
}

func (prs *ProviderRelayService) resolveRelayEndpoint(kind string, provider Provider, routeEndpoint string) string {
	if strings.EqualFold(kind, ProviderKindCodex) {
		return provider.ResolveOpenAIUpstreamEndpoint(routeEndpoint)
	}

	if strings.TrimSpace(provider.APIEndpoint) != "" {
		return provider.GetEffectiveEndpoint(routeEndpoint)
	}

	if strings.EqualFold(kind, "claude") &&
		routeEndpoint == "/v1/messages" &&
		provider.GetUpstreamProtocol() == UpstreamProtocolOpenAIChat {
		return "/v1/responses"
	}

	return provider.GetEffectiveEndpoint(routeEndpoint)
}

func (prs *ProviderRelayService) proxyHandler(kind string, endpoint string) gin.HandlerFunc {
	return func(c *gin.Context) {
		trace := codexTraceFromContext(c.Request.Context())
		var bodyBytes []byte
		var peakBodyBytes int
		if c.Request.Body != nil {
			data, err := readHTTPRequestBody(c.Request)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
				return
			}
			bodyBytes = data
			peakBodyBytes = len(bodyBytes)
			c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		}
		defer func() {
			bodyBytes = nil
			maybeReleaseLargePayloadMemory(peakBodyBytes)
		}()
		trace.setBodyBytes(int64(len(bodyBytes)))
		trace.mark("body_read_done")
		if len(bodyBytes) >= 300*1024 && (kind == ProviderKindCodex || kind == ProviderKindClaude) {
			if slimmed, slimStats := slimRequestInlineImages(bodyBytes); slimStats.CompressedCount > 0 {
				fmt.Printf("[Payload Slim] kind=%s images=%d/%d raw_kb=%.1f -> slim_kb=%.1f (saved %.1f%%, cache_hits=%d)\n",
					kind, slimStats.CompressedCount, slimStats.TotalFound,
					float64(len(bodyBytes))/1024, float64(len(slimmed))/1024,
					(1-float64(len(slimmed))/float64(len(bodyBytes)))*100,
					slimStats.CacheHits,
				)
				bodyBytes = slimmed
				c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				trace.setBodyBytes(int64(len(bodyBytes)))
			}
		}

		isStream := gjson.GetBytes(bodyBytes, "stream").Bool()
		if kind == ProviderKindCodex && strings.EqualFold(endpoint, "/v1/chat/completions") && isStream {
			bodyBytes = ensureChatCompletionUsageOption(bodyBytes)
		}
		requestedModel := gjson.GetBytes(bodyBytes, "model").String()
		c.Set(requestedModelContextKey, requestedModel)
		trace.setModel(requestedModel)
		clientHeaders := cloneHeaders(c.Request.Header)
		codexSessionRequest := prs.attachCodexSessionRequest(c, kind, endpoint, bodyBytes, clientHeaders)

		// 如果未指定模型，记录警告但不拦截
		if requestedModel == "" {
			fmt.Printf("[WARN] 请求未指定模型名，无法执行模型智能降级\n")
		}

		providers, err := prs.providerService.LoadProviders(kind)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load providers"})
			return
		}
		accessSkippedCount := 0
		if kind == ProviderKindCodex || kind == ProviderKindClaude {
			relayKey, keyErr := prs.relayKeyForRequest(c)
			if keyErr != nil {
				if kind == ProviderKindClaude {
					writeClaudeRelayKeyError(c, http.StatusUnauthorized, "authentication_error", "relay key no longer exists")
				} else {
					writeOpenAIQuotaServiceError(c, http.StatusUnauthorized, "relay_key_not_found", "relay key no longer exists")
				}
				return
			}
			allowlist, restricted := relayKeyProviderAccess(relayKey, kind)
			providers, accessSkippedCount = filterProvidersByAllowlist(allowlist, restricted, providers)
			if restricted && len(providers) == 0 {
				if kind == ProviderKindClaude {
					writeClaudeRelayKeyError(c, http.StatusForbidden, "permission_error", "Relay key is not allowed to access any configured Claude provider")
				} else {
					writeOpenAIProviderAccessDenied(c)
				}
				return
			}
			if accessSkippedCount > 0 {
				fmt.Printf("[INFO] %s relay key provider 白名单已过滤 %d 个 provider\n", kind, accessSkippedCount)
			}
		}

		codexNamespaceConflict := false
		codexNamespaceConflictInspected := false
		if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) {
			conflict, inspectErr := HasCodexMultiAgentNamespaceConflict(bodyBytes)
			if inspectErr != nil {
				fmt.Printf("[WARN] Codex 多代理 namespace 兼容检查失败，继续按原请求调度: %v\n", inspectErr)
			} else {
				codexNamespaceConflict = conflict
			}
			codexNamespaceConflictInspected = true
		}

		active := make([]Provider, 0, len(providers))
		skippedCount := accessSkippedCount
		for _, provider := range providers {
			// 基础过滤：enabled、URL、APIKey
			if !provider.Enabled || provider.APIURL == "" || provider.APIKey == "" {
				continue
			}

			// 配置验证：失败则自动跳过
			if errs := provider.ValidateConfiguration(); len(errs) > 0 {
				fmt.Printf("[WARN] Provider %s 配置验证失败，已自动跳过: %v\n", provider.Name, errs)
				skippedCount++
				continue
			}

			// 核心过滤：只保留支持请求模型的 provider
			if requestedModel != "" && !provider.IsModelSupported(requestedModel) {
				fmt.Printf("[INFO] Provider %s 不支持模型 %s，已跳过\n", provider.Name, requestedModel)
				skippedCount++
				continue
			}

			if kind == ProviderKindCodex && !provider.SupportsOpenAIEndpoint(endpoint) {
				fmt.Printf("[INFO] Provider %s 不支持入口 %s，已跳过\n", provider.Name, endpoint)
				skippedCount++
				continue
			}

			// 黑名单检查：跳过已拉黑的 provider
			if isBlacklisted, until := prs.blacklistService.IsBlacklisted(kind, provider.Name); isBlacklisted {
				fmt.Printf("⛔ Provider %s 已拉黑，过期时间: %v\n", provider.Name, until.Format("15:04:05"))
				skippedCount++
				continue
			}

			if provider.CodexMultiAgentNamespaceRewrite && kind == ProviderKindCodex &&
				isResponsesEndpoint(prs.resolveRelayEndpoint(kind, provider, endpoint)) {
				if !codexNamespaceConflictInspected {
					conflict, inspectErr := HasCodexMultiAgentNamespaceConflict(bodyBytes)
					if inspectErr != nil {
						fmt.Printf("[WARN] Codex 多代理 namespace 兼容检查失败，继续按原请求调度: %v\n", inspectErr)
					} else {
						codexNamespaceConflict = conflict
					}
					codexNamespaceConflictInspected = true
				}
				if codexNamespaceConflict {
					fmt.Printf("[INFO] Provider %s 因请求同时定义 collaboration 与 agents namespace，已跳过\n", provider.Name)
					skippedCount++
					continue
				}
			}

			active = append(active, provider)
		}
		active = prs.preferCodexStickyProvider(codexSessionRequest, active)

		if len(active) == 0 {
			if requestedModel != "" {
				c.JSON(http.StatusNotFound, gin.H{
					"error": fmt.Sprintf("没有可用的 provider 支持模型 '%s'（已跳过 %d 个不兼容的 provider）", requestedModel, skippedCount),
				})
			} else {
				c.JSON(http.StatusNotFound, gin.H{"error": "no providers available"})
			}
			return
		}

		fmt.Printf("[INFO] 找到 %d 个可用的 provider（已过滤 %d 个）：", len(active), skippedCount)
		for _, p := range active {
			fmt.Printf("%s ", p.Name)
		}
		fmt.Println()
		trace.mark("provider_selected")

		// 按 Level 分组
		levelGroups := make(map[int][]Provider)
		for _, provider := range active {
			level := provider.Level
			if level <= 0 {
				level = 1 // 未配置或零值时默认为 Level 1
			}
			levelGroups[level] = append(levelGroups[level], provider)
		}

		// 获取所有 level 并升序排序
		levels := make([]int, 0, len(levelGroups))
		for level := range levelGroups {
			levels = append(levels, level)
		}
		sort.Ints(levels)

		fmt.Printf("[INFO] 共 %d 个 Level 分组：%v\n", len(levels), levels)

		query := flattenQuery(c.Request.URL.Query())

		// 获取拉黑功能开关状态
		blacklistEnabled := prs.blacklistService.ShouldUseFixedMode()

		// 【拉黑模式】：同 Provider 重试直到被拉黑，然后切换到下一个 Provider
		// 设计目标：Claude Code 单次请求最多重试 3 次，但拉黑阈值可能是 5
		// 通过内部重试机制，在单次请求中累积足够失败次数触发拉黑
		if blacklistEnabled {
			// 缓存轮询设置（单次请求级别，避免重复读取配置文件）
			roundRobinSettingEnabled := prs.isRoundRobinSettingEnabled()
			if roundRobinSettingEnabled {
				fmt.Printf("[INFO] 🔒 拉黑模式 + 轮询负载均衡\n")
			} else {
				fmt.Printf("[INFO] 🔒 拉黑模式（顺序调度）\n")
			}

			// 获取重试配置
			retryConfig := prs.blacklistService.GetRetryConfig()
			maxRetryPerProvider := retryConfig.FailureThreshold
			retryWaitSeconds := retryConfig.RetryWaitSeconds
			fmt.Printf("[INFO] 重试配置: 每 Provider 最多 %d 次重试，间隔 %d 秒\n",
				maxRetryPerProvider, retryWaitSeconds)

			var lastError error
			var lastProvider string
			var lastConcurrencyErr *ProviderConcurrencyError
			nonConcurrencyAttempts := 0
			totalAttempts := 0

			// 遍历所有 Level 和 Provider
			for _, level := range levels {
				providersInLevel := levelGroups[level]

				// 如果启用轮询，对同 Level 的 providers 进行轮询排序
				if roundRobinSettingEnabled && (codexSessionRequest == nil || codexSessionRequest.stickyProvider == "") {
					providersInLevel = prs.roundRobinOrder(kind, level, providersInLevel)
				}

				fmt.Printf("[INFO] === 尝试 Level %d（%d 个 provider）===\n", level, len(providersInLevel))

				for _, provider := range providersInLevel {
					// 检查是否已被拉黑（跳过已拉黑的 provider）
					if blacklisted, until := prs.blacklistService.IsBlacklisted(kind, provider.Name); blacklisted {
						fmt.Printf("[INFO] ⏭️ 跳过已拉黑的 Provider: %s (解禁时间: %v)\n", provider.Name, until)
						continue
					}

					// 获取实际模型名
					effectiveModel := provider.GetEffectiveModel(requestedModel)
					currentBodyBytes := bodyBytes
					if effectiveModel != requestedModel && requestedModel != "" {
						fmt.Printf("[INFO] Provider %s 映射模型: %s -> %s\n", provider.Name, requestedModel, effectiveModel)
						modifiedBody, err := ReplaceModelInRequestBody(bodyBytes, effectiveModel)
						if err != nil {
							fmt.Printf("[ERROR] 模型映射失败: %v，跳过此 Provider\n", err)
							continue
						}
						currentBodyBytes = modifiedBody
					}

					// 获取有效端点
					effectiveEndpoint := prs.resolveRelayEndpoint(kind, provider, endpoint)

					// 同 Provider 内重试循环
					for retryCount := 0; retryCount < maxRetryPerProvider; retryCount++ {
						totalAttempts++

						// 再次检查是否已被拉黑（重试过程中可能被拉黑）
						if blacklisted, _ := prs.blacklistService.IsBlacklisted(kind, provider.Name); blacklisted {
							fmt.Printf("[INFO] 🚫 Provider %s 已被拉黑，切换到下一个\n", provider.Name)
							break
						}

						fmt.Printf("[INFO] [拉黑模式] Provider: %s (Level %d) | 重试 %d/%d | Model: %s\n",
							provider.Name, level, retryCount+1, maxRetryPerProvider, effectiveModel)

						startTime := time.Now()
						trace.markOnce("dispatch")
						trace.setProvider(provider.Name)
						ok, err := prs.forwardRequestWithConcurrency(c, kind, provider, effectiveEndpoint, query, clientHeaders, currentBodyBytes, isStream, effectiveModel)
						duration := time.Since(startTime)

						if ok {
							// SSE 截断：响应已透传给客户端无法重发，但按 provider 失败计数，
							// 客户端（codex CLI）自行重试时不再路由回该 provider
							if errors.Is(err, errStreamTruncated) {
								fmt.Printf("[INFO] ⚠️ 成功但截断: %s | 耗时: %.2fs | 记为失败\n", provider.Name, duration.Seconds())
								if err := prs.blacklistService.RecordFailure(kind, provider.Name); err != nil {
									fmt.Printf("[ERROR] 记录失败到黑名单失败: %v\n", err)
								}
								return
							}
							fmt.Printf("[INFO] ✓ 成功: %s | 重试 %d 次 | 耗时: %.2fs\n",
								provider.Name, retryCount+1, duration.Seconds())
							if err := prs.blacklistService.RecordSuccess(kind, provider.Name); err != nil {
								fmt.Printf("[WARN] 清零失败计数失败: %v\n", err)
							}
							prs.setLastUsedProvider(kind, provider.Name)
							return
						}
						if cerr, abort := isProviderConcurrencyAbort(err); abort {
							fmt.Printf("[Concurrency] 🛑 Provider %s 排队超时 (%.2fs, 上限=%d)，按 wait 策略直接返回 429\n",
								provider.Name, cerr.Waited.Seconds(), cerr.Limit)
							writeProviderConcurrencyExceeded(c, kind, cerr)
							return
						}
						if cerr, failover := isProviderConcurrencyFailover(err); failover {
							fmt.Printf("[Concurrency] ⏭️ Provider %s 已达最大并发 (%d, 策略=%s)，跳过并切换其他渠道（不计失败）\n",
								provider.Name, cerr.Limit, cerr.Overflow)
							lastConcurrencyErr = cerr
							break
						}
						if errors.Is(err, ErrCodexMultiAgentNamespaceConflict) {
							fmt.Printf("[INFO] Provider %s 与请求的多代理 namespace 定义不兼容，切换到下一个\n", provider.Name)
							break
						}

						nonConcurrencyAttempts++
						// 失败处理
						lastError = err
						lastProvider = provider.Name

						errorMsg := "未知错误"
						if err != nil {
							errorMsg = err.Error()
						}
						fmt.Printf("[WARN] ✗ 失败: %s | 重试 %d/%d | 错误: %s | 耗时: %.2fs\n",
							provider.Name, retryCount+1, maxRetryPerProvider, errorMsg, duration.Seconds())

						// 客户端请求被拒绝（不支持的格式/功能）：直接返回 400，不重试不拉黑
						if errors.Is(err, ErrClientRequestRejected) {
							fmt.Printf("[INFO] 🚫 客户端请求被拒绝: %s\n", errorMsg)
							c.JSON(http.StatusBadRequest, gin.H{
								"type":    "error",
								"error":   map[string]string{"type": "invalid_request_error", "message": errorMsg},
								"message": errorMsg,
							})
							return
						}

						// 客户端中断不计入失败次数，直接返回
						if errors.Is(err, errClientAbort) {
							fmt.Printf("[INFO] 客户端中断，停止重试\n")
							return
						}

						// 记录失败次数（可能触发拉黑）
						if err := prs.blacklistService.RecordFailure(kind, provider.Name); err != nil {
							fmt.Printf("[ERROR] 记录失败到黑名单失败: %v\n", err)
						}

						if shouldSkipProviderRetry(err) {
							break
						}

						// 检查是否刚被拉黑
						if blacklisted, _ := prs.blacklistService.IsBlacklisted(kind, provider.Name); blacklisted {
							fmt.Printf("[INFO] 🚫 Provider %s 达到失败阈值，已被拉黑，切换到下一个\n", provider.Name)
							break
						}

						// 等待后重试（除非是最后一次）
						if retryCount < maxRetryPerProvider-1 {
							fmt.Printf("[INFO] ⏳ 等待 %d 秒后重试...\n", retryWaitSeconds)
							// 客户端已断开时不再等待和重试
							select {
							case <-c.Request.Context().Done():
								return
							case <-time.After(time.Duration(retryWaitSeconds) * time.Second):
							}
						}
					}
				}
			}

			if nonConcurrencyAttempts == 0 && lastConcurrencyErr != nil {
				writeProviderConcurrencyExceeded(c, kind, lastConcurrencyErr)
				return
			}
			// 所有 Provider 都失败或被拉黑
			fmt.Printf("[ERROR] 💥 拉黑模式：所有 Provider 都失败或被拉黑（共尝试 %d 次）\n", totalAttempts)

			errorMsg := "未知错误"
			if lastError != nil {
				errorMsg = lastError.Error()
			}
			c.JSON(http.StatusBadGateway, gin.H{
				"error":         fmt.Sprintf("所有 Provider 都失败或被拉黑，最后尝试: %s - %s", lastProvider, errorMsg),
				"lastProvider":  lastProvider,
				"totalAttempts": totalAttempts,
				"mode":          "blacklist_retry",
				"hint":          "拉黑模式已开启，同 Provider 重试到拉黑再切换。如需立即降级请关闭拉黑功能",
			})
			return
		}

		// 【降级模式】：拉黑功能关闭，失败自动尝试下一个 provider
		roundRobinEnabled := prs.isRoundRobinEnabled()
		if roundRobinEnabled {
			fmt.Printf("[INFO] 🔄 降级模式 + 轮询负载均衡\n")
		} else {
			fmt.Printf("[INFO] 🔄 降级模式（顺序降级）\n")
		}

		var lastError error
		var lastProvider string
		var lastDuration time.Duration
		var lastConcurrencyErr *ProviderConcurrencyError
		nonConcurrencyAttempts := 0
		totalAttempts := 0

		for _, level := range levels {
			providersInLevel := levelGroups[level]

			// 如果启用轮询，对同 Level 的 providers 进行轮询排序
			if roundRobinEnabled && (codexSessionRequest == nil || codexSessionRequest.stickyProvider == "") {
				providersInLevel = prs.roundRobinOrder(kind, level, providersInLevel)
			}

			fmt.Printf("[INFO] === 尝试 Level %d（%d 个 provider）===\n", level, len(providersInLevel))

			for i, provider := range providersInLevel {
				totalAttempts++

				// 获取实际应该使用的模型名
				effectiveModel := provider.GetEffectiveModel(requestedModel)

				// 如果需要映射，修改请求体
				currentBodyBytes := bodyBytes
				if effectiveModel != requestedModel && requestedModel != "" {
					fmt.Printf("[INFO] Provider %s 映射模型: %s -> %s\n", provider.Name, requestedModel, effectiveModel)

					modifiedBody, err := ReplaceModelInRequestBody(bodyBytes, effectiveModel)
					if err != nil {
						fmt.Printf("[ERROR] 替换模型名失败: %v\n", err)
						// 映射失败不应阻止尝试其他 provider
						continue
					}
					currentBodyBytes = modifiedBody
				}

				fmt.Printf("[INFO]   [%d/%d] Provider: %s | Model: %s\n", i+1, len(providersInLevel), provider.Name, effectiveModel)

				// 尝试发送请求
				// 获取有效的端点（用户配置优先）
				effectiveEndpoint := prs.resolveRelayEndpoint(kind, provider, endpoint)
				startTime := time.Now()
				trace.markOnce("dispatch")
				trace.setProvider(provider.Name)
				ok, err := prs.forwardRequestWithConcurrency(c, kind, provider, effectiveEndpoint, query, clientHeaders, currentBodyBytes, isStream, effectiveModel)
				duration := time.Since(startTime)

				if ok {
					// SSE 截断：响应已透传给客户端无法重发，但按 provider 失败计数，
					// 客户端（codex CLI）自行重试时不再路由回该 provider
					if errors.Is(err, errStreamTruncated) {
						fmt.Printf("[INFO]   ⚠️ Level %d 成功但截断: %s | 耗时: %.2fs | 记为失败\n", level, provider.Name, duration.Seconds())
						if err := prs.blacklistService.RecordFailure(kind, provider.Name); err != nil {
							fmt.Printf("[ERROR] 记录失败到黑名单失败: %v\n", err)
						}
						return
					}
					fmt.Printf("[INFO]   ✓ Level %d 成功: %s | 耗时: %.2fs\n", level, provider.Name, duration.Seconds())

					// 成功：清零连续失败计数
					if err := prs.blacklistService.RecordSuccess(kind, provider.Name); err != nil {
						fmt.Printf("[WARN] 清零失败计数失败: %v\n", err)
					}

					// 记录最后使用的供应商
					prs.setLastUsedProvider(kind, provider.Name)

					return // 成功，立即返回
				}
				if cerr, abort := isProviderConcurrencyAbort(err); abort {
					fmt.Printf("[Concurrency] 🛑 Provider %s 排队超时 (%.2fs, 上限=%d)，按 wait 策略直接返回 429\n",
						provider.Name, cerr.Waited.Seconds(), cerr.Limit)
					writeProviderConcurrencyExceeded(c, kind, cerr)
					return
				}
				if cerr, failover := isProviderConcurrencyFailover(err); failover {
					fmt.Printf("[Concurrency] ⏭️ Provider %s 已达最大并发 (%d, 策略=%s)，跳过并切换其他渠道（不计失败）\n",
						provider.Name, cerr.Limit, cerr.Overflow)
					lastConcurrencyErr = cerr
					continue
				}
				if errors.Is(err, ErrCodexMultiAgentNamespaceConflict) {
					fmt.Printf("[INFO] Provider %s 与请求的多代理 namespace 定义不兼容，切换到下一个\n", provider.Name)
					continue
				}

				nonConcurrencyAttempts++
				// 失败：记录错误并尝试下一个
				lastError = err
				lastProvider = provider.Name
				lastDuration = duration

				errorMsg := "未知错误"
				if err != nil {
					errorMsg = err.Error()
				}
				fmt.Printf("[WARN]   ✗ Level %d 失败: %s | 错误: %s | 耗时: %.2fs\n",
					level, provider.Name, errorMsg, duration.Seconds())

				// 客户端请求被拒绝（不支持的格式/功能）：直接返回 400，不重试不拉黑
				if errors.Is(err, ErrClientRequestRejected) {
					fmt.Printf("[INFO] 🚫 客户端请求被拒绝: %s\n", errorMsg)
					c.JSON(http.StatusBadRequest, gin.H{
						"type":    "error",
						"error":   map[string]string{"type": "invalid_request_error", "message": errorMsg},
						"message": errorMsg,
					})
					return
				}

				// 客户端中断不计入失败次数
				if errors.Is(err, errClientAbort) {
					fmt.Printf("[INFO] 客户端中断，停止后续降级: %s\n", provider.Name)
					return
				} else if err := prs.blacklistService.RecordFailure(kind, provider.Name); err != nil {
					fmt.Printf("[ERROR] 记录失败到黑名单失败: %v\n", err)
				}

				// 发送切换通知：检查是否有下一个可用的 provider
				if prs.notificationService != nil {
					nextProvider := ""
					// 先查找同级别的下一个
					if i+1 < len(providersInLevel) {
						nextProvider = providersInLevel[i+1].Name
					} else {
						// 查找下一个 level 的第一个 provider
						for _, nextLevel := range levels {
							if nextLevel > level && len(levelGroups[nextLevel]) > 0 {
								nextProvider = levelGroups[nextLevel][0].Name
								break
							}
						}
					}
					if nextProvider != "" {
						prs.notificationService.NotifyProviderSwitch(SwitchNotification{
							FromProvider: provider.Name,
							ToProvider:   nextProvider,
							Reason:       errorMsg,
							Platform:     kind,
						})
					}
				}
			}

			fmt.Printf("[WARN] Level %d 的所有 %d 个 provider 均失败，尝试下一 Level\n", level, len(providersInLevel))
		}

		if nonConcurrencyAttempts == 0 && lastConcurrencyErr != nil {
			writeProviderConcurrencyExceeded(c, kind, lastConcurrencyErr)
			return
		}
		// 所有 provider 都失败，返回 502
		errorMsg := "未知错误"
		if lastError != nil {
			errorMsg = lastError.Error()
		}
		fmt.Printf("[ERROR] 所有 %d 个 provider 均失败，最后尝试: %s | 错误: %s\n",
			totalAttempts, lastProvider, errorMsg)

		c.JSON(http.StatusBadGateway, gin.H{
			"error":          fmt.Sprintf("所有 %d 个 provider 均失败，最后错误: %s", totalAttempts, errorMsg),
			"last_provider":  lastProvider,
			"last_duration":  fmt.Sprintf("%.2fs", lastDuration.Seconds()),
			"total_attempts": totalAttempts,
		})
	}
}

func (prs *ProviderRelayService) forwardRequest(
	c *gin.Context,
	kind string,
	provider Provider,
	endpoint string,
	query map[string]string,
	clientHeaders map[string]string,
	bodyBytes []byte,
	isStream bool,
	model string,
) (bool, error) {
	targetURL := joinURL(provider.APIURL, endpoint)
	headers := cloneMap(clientHeaders)

	// ========== count_tokens 本地估算（协议转换之前拦截）==========
	if kind == "claude" && strings.HasSuffix(endpoint, "/count_tokens") {
		supportsCountTokens := provider.SupportsCountTokens == nil || *provider.SupportsCountTokens
		if !supportsCountTokens {
			estimatedTokens := estimateInputTokens(bodyBytes)
			c.JSON(http.StatusOK, gin.H{
				"input_tokens": estimatedTokens,
			})
			return true, nil
		}
	}

	// ========== 协议转换检测 ==========
	upstreamProtocol := provider.ResolveUpstreamProtocol(endpoint)
	var sseConverter SSEProtocolConverter
	useResponsesTransform := false
	requestNamespaceRewritten := false
	var convertInfo ConvertInfo
	webSearchFallback, hasWebSearchFallback := claudeWebSearchFallbackRequest{}, false
	if kind == "claude" && upstreamProtocol == UpstreamProtocolOpenAIChat {
		webSearchFallback, hasWebSearchFallback = detectClaudeWebSearchFallbackRequest(bodyBytes)
	}

	if kind == "claude" && strings.HasSuffix(endpoint, "/count_tokens") && upstreamProtocol != UpstreamProtocolAnthropic {
		return false, NewClientRequestRejectedError("当前 OpenAI Compatible Claude 供应商暂不支持 /v1/messages/count_tokens")
	}

	// Codex 客户端本身就是 OpenAI Responses 协议，请求体和响应体都应直接透传。
	// 只有 Claude / 自定义 CLI 的 Anthropic Messages 入口才需要做协议转换。
	shouldConvertOpenAICompatiblePayload := kind != "codex"

	// 如果上游是 OpenAI Compatible，需要转换请求体
	if upstreamProtocol == UpstreamProtocolOpenAIChat && shouldConvertOpenAICompatiblePayload {
		fmt.Printf("[协议转换] Provider %s 使用 OpenAI Compatible 协议\n", provider.Name)

		var (
			convertedBody []byte
			info          ConvertInfo
			err           error
		)

		if isResponsesEndpoint(endpoint) {
			convertedBody, info, err = ConvertAnthropicToOpenAIResponses(bodyBytes, ResponsesConvertOptions{
				AllowWebSearch: provider.SupportsWebSearch || hasWebSearchFallback,
				ProviderName:   provider.Name,
			})
			if err == nil {
				useResponsesTransform = true
				if isStream {
					sseConverter = NewResponsesToAnthropicSSEConverter(model)
				}
			}
		} else {
			opts := DefaultConvertOptions()
			convertedBody, info, err = ConvertAnthropicToOpenAI(bodyBytes, opts)
			if err == nil && isStream {
				sseConverter = NewOpenAIToAnthropicSSEConverter(model)
			}
		}

		if err != nil {
			// 客户端请求被拒绝（不支持的功能）
			return false, err
		}

		bodyBytes = convertedBody
		convertInfo = info

		// 打印转换信息
		if len(info.DroppedMetadataKeys) > 0 {
			fmt.Printf("[协议转换] 丢弃 metadata keys: %v\n", info.DroppedMetadataKeys)
		}
		if len(info.DroppedFields) > 0 {
			fmt.Printf("[协议转换] 丢弃顶层字段: %v\n", info.DroppedFields)
		}
		if info.MappedUser != "" {
			fmt.Printf("[协议转换] metadata.user_id -> user: %s\n", info.MappedUser)
		}

	}
	_ = convertInfo // 避免未使用警告

	if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) && provider.CodexMultiAgentNamespaceRewrite {
		rewrittenBody, modified, err := RewriteCodexMultiAgentRequest(bodyBytes)
		if errors.Is(err, ErrCodexMultiAgentNamespaceConflict) {
			return false, fmt.Errorf("%w: provider %s cannot merge collaboration and agents", ErrCodexMultiAgentNamespaceConflict, provider.Name)
		}
		if err != nil {
			fmt.Printf("[WARN] Provider %s Codex 多代理 namespace 请求改写失败，继续透传原请求: %v\n", provider.Name, err)
		} else if modified > 0 {
			bodyBytes = rewrittenBody
			requestNamespaceRewritten = true
			fmt.Printf("[Codex Multi-Agent Namespace] Provider=%s direction=collaboration->agents modified=%d\n", provider.Name, modified)
		}
	}

	if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) && provider.BridgeResponsesInstructions {
		bridgedBody, bridged, err := BridgeResponsesInstructionsFromInput(bodyBytes)
		if err != nil {
			fmt.Printf("[WARN] Provider %s Responses instructions 兼容处理失败，继续透传原请求: %v\n", provider.Name, err)
		} else if bridged {
			bodyBytes = bridgedBody
			fmt.Printf("[INFO] Provider %s 已为 Responses 请求补齐顶层 instructions\n", provider.Name)
		}
	}

	if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) && provider.ForceResponsesStoreFalse {
		bridgedBody, bridged, err := ForceResponsesStoreFalse(bodyBytes)
		if err != nil {
			fmt.Printf("[WARN] Provider %s Responses store=false 兼容处理失败，继续透传原请求: %v\n", provider.Name, err)
		} else if bridged {
			bodyBytes = bridgedBody
			fmt.Printf("[INFO] Provider %s 已为 Responses 请求显式设置 store=false\n", provider.Name)
		}
	}

	if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) {
		dropFields := provider.GetResponsesDropFields()
		if len(dropFields) > 0 {
			bridgedBody, removedFields, err := DropResponsesFields(bodyBytes, dropFields)
			if err != nil {
				fmt.Printf("[WARN] Provider %s Responses 字段移除兼容处理失败，继续透传原请求: %v\n", provider.Name, err)
			} else if len(removedFields) > 0 {
				bodyBytes = bridgedBody
				fmt.Printf("[INFO] Provider %s 已为 Responses 请求移除顶层字段: %v\n", provider.Name, removedFields)
			}
		}
	}
	// Let net/http negotiate compression itself so RawResponse.Body is
	// transparently decompressed before usage parsing, quota settlement and the
	// various compatibility hooks inspect it.  Keeping a client-sent
	// Accept-Encoding header (Claude Code sends gzip) disables Go's automatic
	// decompression: upstreams that gzip SSE (e.g. CLIProxyAPI) then reach the
	// usage hooks as compressed bytes and every request is logged with 0 tokens.
	deleteHeaderCaseInsensitive(headers, "accept-encoding")

	removeInboundAuthHeaders(headers)

	// 根据认证方式设置请求头（默认 Bearer，与 v2.2.x 保持一致）
	authType := strings.ToLower(strings.TrimSpace(provider.ConnectivityAuthType))
	switch authType {
	case "x-api-key":
		// 仅当用户显式选择 x-api-key 时使用（Anthropic 官方 API）
		headers["x-api-key"] = provider.APIKey
		// 只有 Anthropic 协议才注入 anthropic-version
		if upstreamProtocol == UpstreamProtocolAnthropic {
			headers["anthropic-version"] = "2023-06-01"
		}
	case "", "bearer":
		// 默认使用 Bearer token（兼容所有第三方中转）
		headers["Authorization"] = fmt.Sprintf("Bearer %s", provider.APIKey)
	default:
		// 自定义 Header 名
		headerName := strings.TrimSpace(provider.ConnectivityAuthType)
		if headerName == "" || strings.EqualFold(headerName, "custom") {
			headerName = "Authorization"
		}
		headers[headerName] = provider.APIKey
	}

	// OpenAI 协议时移除 Anthropic 专用头
	if upstreamProtocol == UpstreamProtocolOpenAIChat {
		deleteHeaderCaseInsensitive(headers, "anthropic-version")
		deleteHeaderCaseInsensitive(headers, "anthropic-beta")
		deleteHeaderCaseInsensitive(headers, "x-api-key")
		// 确保使用 Bearer 认证
		if headers["Authorization"] == "" {
			headers["Authorization"] = fmt.Sprintf("Bearer %s", provider.APIKey)
		}
	}

	if _, ok := headers["Accept"]; !ok {
		headers["Accept"] = "application/json"
	}

	// Codex 降智检测：流式/非流式都先完整缓冲响应，判定 reasoning_tokens 命中阈值后同 provider 重发。
	// 在建立顶层 requestLog 之前分流，避免与单次转发的日志/active-tracker 冲突。
	if shouldDetectCodexDegradation(prs.appSettings, kind, endpoint) {
		return prs.forwardCodexWithDegradationRetry(c, provider, endpoint, query, headers, bodyBytes, isStream, model, requestNamespaceRewritten)
	}

	var historyAttempt *codexHistoryAttempt
	if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) {
		bodyBytes, headers, historyAttempt = prs.prepareCodexHistoryAttempt(c, provider.Name, headers, bodyBytes)
		if historyAttempt != nil {
			historyAttempt.inspectEmpty = historyAttempt.unknownOwner ||
				(historyAttempt.sessionRequest == nil && requestNamespaceRewritten)
		}
	}

	requestLog := &ReqeustLog{
		Platform:   kind,
		Provider:   provider.Name,
		Model:      model,
		IsStream:   isStream,
		RelayKeyID: relayKeyIDFromContext(c),
		ClientIP:   clientIPFromRequest(c.Request),
	}
	populateRequestLogIdentity(c, requestLog)
	requestLog.attachCodexTrace(codexTraceFromContext(c.Request.Context()))
	start := time.Now()
	activeRequestID := defaultActiveRequestTracker.Start(requestLog, start)
	requestLog.ActiveRequestID = activeRequestID
	defer func() {
		defer defaultActiveRequestTracker.Finish(activeRequestID)
		writeAttemptLog(requestLog, start)
	}()

	if hasWebSearchFallback {
		fmt.Printf("[WebSearchFallback] Provider %s 命中 Claude WebSearch 请求，直接使用本地 fallback\n", provider.Name)
		return prs.serveClaudeWebSearchFallback(c, webSearchFallback, isStream, model, requestLog)
	}

	if isClientAbortError(c.Request.Context(), c.Request.Context().Err()) {
		requestLog.SkipLog = true
		return false, errClientAbort
	}

	var resp *xrequest.Response
	var err error
	requestCtx := c.Request.Context()
	if kind == ProviderKindCodex && prs.relayQuota != nil && relayKeyIDFromContext(c) != "" {
		requestCtx = withCodexQuotaAttemptTracker(requestCtx, &codexQuotaAttemptTracker{
			service: prs, keyID: relayKeyIDFromContext(c), provider: provider.Name, model: model,
		})
	}
	if kind == ProviderKindCodex {
		if isCLIProxyAPIProvider(provider, targetURL) {
			requestCtx = withUpstreamRequestGzip(requestCtx)
		}
		// Codex /responses and /v1/chat/completions can both return a
		// capacity failure in a successful (HTTP 200) SSE/JSON envelope.
		// Inspect both routes before handing the body to the client so the
		// outer provider scheduler can retry and record the failure.
		resp, err = prs.postCodexResponsesRequestWithCapacityPreflight(
			requestCtx,
			targetURL,
			query,
			headers,
			bodyBytes,
			isStream,
			provider.Name,
			model,
			historyAttempt,
		)
	} else {
		req := xrequest.New().
			SetHeaders(headers).
			SetQueryParams(query).
			SetRetry(1, 500*time.Millisecond).
			SetClient(prs.httpClient).
			WithContext(requestCtx).
			SetBody(bytes.NewReader(bodyBytes))
		resp, err = req.Post(targetURL)
	}

	// 无论成功失败，先尝试记录 HttpCode
	if resp != nil {
		requestLog.HttpCode = resp.StatusCode()
	} else if recordCodexPreflightFailure(requestLog, err) {
		return false, err
	}

	// OpenAI-compatible providers can report model capacity in an HTTP 200
	// response.  Claude requests converted to OpenAI Responses/Chat use the
	// generic xrequest path, so inspect those envelopes here as well; otherwise
	// the terminal error would be forwarded as a successful conversation.
	if err == nil && resp != nil && kind != ProviderKindCodex && upstreamProtocol == UpstreamProtocolOpenAIChat &&
		isOpenAICompatibleCapacityEndpoint(endpoint, targetURL) {
		capacityErr, inspectErr := codexResponseCapacityFailure(requestCtx, resp, isStream, provider.Name, prs.appSettings.CodexCapacityPreflightMaxWait())
		if inspectErr != nil {
			return false, inspectErr
		}
		if capacityErr != nil {
			if resp.RawResponse != nil && resp.RawResponse.Body != nil {
				_ = resp.RawResponse.Body.Close()
			}
			requestLog.HttpCode = capacityErr.StatusCode
			resp = nil
			err = capacityErr
			logCodexCapacityFailure(provider.Name, capacityErr)
		}
	}

	if hasWebSearchFallback && isUnsupportedWebSearchToolError(resp, err) {
		fmt.Printf("[WebSearchFallback] Provider %s 不支持 web_search_preview，切换到本地 fallback\n", provider.Name)
		return prs.serveClaudeWebSearchFallback(c, webSearchFallback, isStream, model, requestLog)
	}

	if err != nil {
		if isClientAbortError(c.Request.Context(), err) {
			requestLog.SkipLog = true
			return false, fmt.Errorf("%w: %v", errClientAbort, err)
		}
		// resp 存在但 err != nil：可能是客户端中断，不计入失败
		if resp != nil && requestLog.HttpCode == 0 {
			requestLog.SkipLog = true
			fmt.Printf("[INFO] Provider %s 响应存在但状态码为0，判定为客户端中断\n", provider.Name)
			return false, fmt.Errorf("%w: %v", errClientAbort, err)
		}
		// 尝试从响应体提取供应商原始错误信息
		if resp != nil {
			if upstreamBody := extractUpstreamError(resp); upstreamBody != "" {
				setRequestLogError(requestLog, upstreamBody)
				if kind == ProviderKindCodex {
					CodexParseTokenUsageFromResponse(resp.String(), requestLog)
				}
				return false, &upstreamHTTPStatusError{status: resp.StatusCode(), message: upstreamBody}
			}
		}
		setRequestLogError(requestLog, err.Error())
		if requestLog.HttpCode == http.StatusTooManyRequests {
			return false, &upstreamHTTPStatusError{status: requestLog.HttpCode, message: err.Error()}
		}
		return false, err
	}

	if resp == nil {
		setRequestLogError(requestLog, "empty response")
		return false, fmt.Errorf("empty response")
	}

	status := requestLog.HttpCode

	// 上游未实现 count_tokens（New API 等返回 404/405/501）：回退到本地估算，
	// 不记为失败、不触发降级，客户端仍拿到可用的 token 数。
	if kind == ProviderKindClaude && strings.HasSuffix(endpoint, "/count_tokens") && isUnsupportedEndpointStatus(status) {
		if resp.RawResponse != nil && resp.RawResponse.Body != nil {
			_ = resp.RawResponse.Body.Close()
		}
		requestLog.SkipLog = true
		c.JSON(http.StatusOK, gin.H{"input_tokens": estimateInputTokens(bodyBytes)})
		return true, nil
	}

	if resp.Error() != nil {
		if isClientAbortError(c.Request.Context(), resp.Error()) {
			requestLog.SkipLog = true
			return false, fmt.Errorf("%w: %v", errClientAbort, resp.Error())
		}
		// resp 存在、有错误、但状态码为 0：客户端中断，不计入失败
		if status == 0 {
			requestLog.SkipLog = true
			fmt.Printf("[INFO] Provider %s 响应错误但状态码为0，判定为客户端中断\n", provider.Name)
			return false, fmt.Errorf("%w: %v", errClientAbort, resp.Error())
		}
		// 优先使用 extractUpstreamError 提取完整错误（覆盖 SSE 空 body 场景）
		errMsg := strings.TrimSpace(resp.Error().Error())
		if errMsg == "" {
			if upstreamBody := extractUpstreamError(resp); upstreamBody != "" {
				errMsg = upstreamBody
			}
		}
		if errMsg != "" {
			setRequestLogError(requestLog, errMsg)
			if kind == ProviderKindCodex {
				CodexParseTokenUsageFromResponse(resp.String(), requestLog)
			}
			return false, &upstreamHTTPStatusError{status: status, message: errMsg}
		}
		setRequestLogError(requestLog, fmt.Sprintf("upstream status %d", status))
		return false, &upstreamHTTPStatusError{status: status}
	}

	responseObservation := codexResponseObservation{}
	responseObservation.onSuccess = func() {
		prs.commitCodexSessionAttempt(historyAttempt, &responseObservation)
	}
	writeUpstreamResponse := func() error {
		if useResponsesTransform && !isStream {
			return writeTransformedJSONResponse(c.Writer, resp, requestLog)
		}
		if sseConverter != nil && isStream {
			_, copyErr := writeStreamingResponse(c.Writer, resp, requestLog, start, protocolConvertHook(sseConverter, kind, requestLog))
			return copyErr
		}
		if requestNamespaceRewritten && !codexResponsePreflightFailedOpen(resp) && detectAndNormalizeJSONResponse(resp, isStream) {
			responseObservation.observePayload(resp.Bytes())
			if kind == ProviderKindCodex {
				CodexParseTokenUsageFromResponse(string(resp.Bytes()), requestLog)
			}
			return writeCodexNamespaceJSONResponse(c.Writer, resp, requestLog, provider.Name)
		}
		if isStreamResponse(resp, isStream) {
			hooks := []xrequest.ResponseHook{ReqeustLogHook(c, kind, requestLog)}
			if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) {
				hooks = append(hooks, responseObservation.Hook())
			}
			responseModified := 0
			responseDiagnostics := codexStreamDiagnostics{}
			if requestNamespaceRewritten {
				hooks = append(hooks, responseDiagnostics.Hook())
				hooks = append(hooks, NewCodexMultiAgentNamespaceSSEHook(&responseModified))
			}
			_, copyErr := writeStreamingResponse(c.Writer, resp, requestLog, start, hooks...)
			if requestNamespaceRewritten {
				responseDiagnostics.LogZeroUsage(provider.Name, requestLog)
			}
			if responseModified > 0 {
				fmt.Printf("[Codex Multi-Agent Namespace] Provider=%s direction=agents->collaboration modified=%d\n", provider.Name, responseModified)
			}
			return copyErr
		}
		if requestNamespaceRewritten {
			responseObservation.observePayload(resp.Bytes())
			if kind == ProviderKindCodex {
				CodexParseTokenUsageFromResponse(string(resp.Bytes()), requestLog)
			}
			return writeCodexNamespaceJSONResponse(c.Writer, resp, requestLog, provider.Name)
		}
		hooks := []xrequest.ResponseHook{ReqeustLogHook(c, kind, requestLog)}
		if kind == ProviderKindCodex && isResponsesEndpoint(endpoint) {
			hooks = append(hooks, func(data []byte) (bool, []byte) {
				responseObservation.observePayload(bytes.TrimSpace(data))
				return true, data
			})
		}
		_, copyErr := resp.ToHttpResponseWriter(c.Writer, hooks...)
		return copyErr
	}

	// 状态码为 0 且无错误：当作成功处理
	if status == 0 {
		fmt.Printf("[WARN] Provider %s 返回状态码 0，但无错误，当作成功处理\n", provider.Name)
		streamed := isStreamResponse(resp, isStream)
		copyErr := writeUpstreamResponse()
		if copyErr == nil {
			if codexStreamLacksTerminalEvent(&responseObservation, kind, endpoint, streamed) {
				// 截断：不 commit session（避免粘连到坏 provider），记 provider 失败
				fmt.Printf("[WARN] Provider %s Codex SSE 流截断（json_payloads=%d 无终止事件），记为失败\n", provider.Name, responseObservation.jsonPayloads)
				setRequestLogError(requestLog, "SSE 流截断：无终止事件")
				return true, errStreamTruncated
			}
			responseObservation.commitIfSuccessful()
		}
		if copyErr != nil {
			if isClientAbortError(c.Request.Context(), copyErr) {
				requestLog.SkipLog = true
				fmt.Printf("[INFO] Provider %s 写回客户端时连接中断，跳过 request_log\n", provider.Name)
				return true, nil
			}
			// 上游读错误（unexpected EOF 等）：流中途断开，部分响应已透传无法重发，
			// 但必须记 provider 失败——否则客户端自行重试时会路由回同一个坏 provider。
			fmt.Printf("[WARN] Provider %s 上游流中断（%v），部分响应已透传，记为失败\n", provider.Name, copyErr)
			setRequestLogError(requestLog, "上游流中断: "+copyErr.Error())
			return true, fmt.Errorf("%w: %v", errStreamTruncated, copyErr)
		}
		return true, nil
	}

	if status >= http.StatusOK && status < http.StatusMultipleChoices {
		streamed := isStreamResponse(resp, isStream)
		copyErr := writeUpstreamResponse()
		if copyErr == nil {
			if codexStreamLacksTerminalEvent(&responseObservation, kind, endpoint, streamed) {
				// 截断：不 commit session（避免粘连到坏 provider），记 provider 失败
				fmt.Printf("[WARN] Provider %s Codex SSE 流截断（json_payloads=%d 无终止事件），记为失败\n", provider.Name, responseObservation.jsonPayloads)
				setRequestLogError(requestLog, "SSE 流截断：无终止事件")
				return true, errStreamTruncated
			}
			responseObservation.commitIfSuccessful()
		}
		if copyErr != nil {
			if isClientAbortError(c.Request.Context(), copyErr) {
				requestLog.SkipLog = true
				fmt.Printf("[INFO] Provider %s 写回客户端时连接中断，跳过 request_log\n", provider.Name)
				return true, nil
			}
			// 上游读错误（unexpected EOF 等）：流中途断开，部分响应已透传无法重发，
			// 但必须记 provider 失败——否则客户端（Claude Code 报 stream disconnected）
			// 自行重试时会路由回同一个坏 provider，反复拿到同样的断流碎片。
			fmt.Printf("[WARN] Provider %s 上游流中断（%v），部分响应已透传，记为失败\n", provider.Name, copyErr)
			setRequestLogError(requestLog, "上游流中断: "+copyErr.Error())
			return true, fmt.Errorf("%w: %v", errStreamTruncated, copyErr)
		}
		// 只要provider返回了2xx状态码，就算成功（复制失败是客户端问题，不是provider问题）
		return true, nil
	}

	// 尝试从响应体提取供应商原始错误信息
	if upstreamBody := extractUpstreamError(resp); upstreamBody != "" {
		setRequestLogError(requestLog, upstreamBody)
		if kind == ProviderKindCodex {
			CodexParseTokenUsageFromResponse(resp.String(), requestLog)
		}
		return false, &upstreamHTTPStatusError{status: status, message: upstreamBody}
	}
	setRequestLogError(requestLog, fmt.Sprintf("upstream status %d", status))
	return false, &upstreamHTTPStatusError{status: status}
}

// isUnsupportedEndpointStatus 上游表示"该接口不存在/不支持"的状态码
func isUnsupportedEndpointStatus(status int) bool {
	return status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented
}

func isResponsesEndpoint(endpoint string) bool {
	return strings.Contains(strings.ToLower(endpoint), "/responses")
}

func isResponsesTargetURL(targetURL string) bool {
	parsed, err := url.Parse(targetURL)
	if err != nil || parsed.Path == "" {
		return isResponsesEndpoint(targetURL)
	}
	path := strings.TrimSuffix(strings.ToLower(parsed.Path), "/")
	return path == "/responses" || strings.HasSuffix(path, "/responses")
}

func isOpenAICompatibleCapacityEndpoint(endpoints ...string) bool {
	for _, endpoint := range endpoints {
		lower := strings.ToLower(endpoint)
		if strings.Contains(lower, "/responses") || strings.Contains(lower, "/chat/completions") {
			return true
		}
	}
	return false
}

// postCodexResponsesRequest avoids xrequest's automatic curl diagnostics,
// which serialize provider credentials and the complete tool request body.
// Namespace rewrite logs remain limited to provider, direction, and count.
func (prs *ProviderRelayService) postCodexResponsesRequest(
	ctx context.Context,
	targetURL string,
	query map[string]string,
	headers map[string]string,
	body []byte,
	providerName string,
) (*xrequest.Response, error) {
	tracker := codexQuotaTrackerFromContext(ctx)
	attemptID := newRelayAttemptID()
	trace := codexTraceFromContext(ctx)
	wireBody := body
	gzippedWire := false
	if upstreamRequestGzipEnabled(ctx) && !hasHeaderCaseInsensitive(headers, "Content-Encoding") {
		if gz, ok := maybeGzipUpstreamBody(body); ok {
			wireBody = gz
			gzippedWire = true
		}
	}
	buildReq := func(rCtx context.Context, payload []byte, isGz bool) (*http.Request, error) {
		r, rErr := http.NewRequestWithContext(rCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
		if rErr != nil {
			return nil, rErr
		}
		qVals := r.URL.Query()
		for key, value := range query {
			qVals.Add(key, value)
		}
		r.URL.RawQuery = qVals.Encode()
		for key, value := range headers {
			if strings.EqualFold(key, "content-length") || strings.EqualFold(key, "transfer-encoding") {
				continue
			}
			r.Header.Set(key, value)
		}
		if isGz {
			r.Header.Set("Content-Encoding", "gzip")
		}
		return r, nil
	}
	reqCtx := withCodexTraceHTTPTracing(ctx, trace, attemptID)
	req, err := buildReq(reqCtx, wireBody, gzippedWire)
	if err != nil {
		if tracker != nil {
			tracker.settle(attemptID, nil)
		}
		return nil, err
	}

	startedAt := time.Now()
	rawResponse, err := prs.httpClient.Do(req)
	if gzippedWire && err == nil && rawResponse != nil && rawResponse.StatusCode == http.StatusUnsupportedMediaType {
		if rawResponse.Body != nil {
			_ = rawResponse.Body.Close()
		}
		if fallbackReq, fbErr := buildReq(reqCtx, body, false); fbErr == nil {
			gzippedWire = false
			wireBody = body
			startedAt = time.Now()
			rawResponse, err = prs.httpClient.Do(fallbackReq)
		}
	}
	if gzippedWire {
		fmt.Printf("[Payload Gzip] provider=%s body_kb=%.1f -> wire_kb=%.1f (saved %.1f%%)\n",
			providerName, float64(len(body))/1024, float64(len(wireBody))/1024,
			(1-float64(len(wireBody))/float64(len(body)))*100,
		)
	}
	status := 0
	if rawResponse != nil {
		status = rawResponse.StatusCode
	}
	if trace != nil {
		trace.setStatus(status)
		attempt, _ := trace.lastAttempt()
		fmt.Printf(
			"[Codex Relay] req=%s attempt=%s provider=%s upstream_headers_ms=%.1f write_ms=%s status=%d error=%t\n",
			trace.requestID, attemptID, providerName,
			float64(time.Since(startedAt).Microseconds())/1000,
			formatTraceMs(attempt.writeMs),
			status,
			err != nil,
		)
	} else {
		fmt.Printf(
			"[Codex Relay] provider=%s upstream_headers_ms=%.1f status=%d error=%t\n",
			providerName,
			float64(time.Since(startedAt).Microseconds())/1000,
			status,
			err != nil,
		)
	}
	if rawResponse == nil {
		if tracker != nil {
			tracker.settle(attemptID, nil)
		}
		return nil, err
	}
	resp := xrequest.NewResponse(rawResponse)
	if tracker != nil {
		tracker.attachResponse(resp, attemptID)
	}
	if rawResponse.StatusCode >= http.StatusBadRequest {
		if inspectErr := bufferCodexErrorResponse(ctx, resp, providerName); inspectErr != nil {
			return resp, inspectErr
		}
	}
	return resp, err
}

type replayResponseBody struct {
	io.Reader
	io.Closer
	failOpen bool
}

func (b *replayResponseBody) codexPreflightFailedOpen() bool {
	return b != nil && b.failOpen
}

type codexPreflightChunk struct {
	data []byte
	err  error
}

// codexPreflightStream is the sole reader of the upstream body while a
// preflight is active. Once inspection finishes, Read continues consuming the
// same chunk channel so no second goroutine can race the upstream connection.
type codexPreflightStream struct {
	source    io.ReadCloser
	chunks    chan codexPreflightChunk
	stop      chan struct{}
	closeOnce sync.Once
	current   []byte
	terminal  error
}

func newCodexPreflightStream(source io.ReadCloser) *codexPreflightStream {
	stream := &codexPreflightStream{
		source: source,
		chunks: make(chan codexPreflightChunk, 4),
		stop:   make(chan struct{}),
	}
	go stream.pump()
	return stream
}

func (s *codexPreflightStream) pump() {
	defer close(s.chunks)
	buf := make([]byte, codexPreflightReadChunkBytes)
	for {
		n, err := s.source.Read(buf)
		if n > 0 {
			data := append([]byte(nil), buf[:n]...)
			select {
			case s.chunks <- codexPreflightChunk{data: data}:
			case <-s.stop:
				return
			}
		}
		if err != nil {
			select {
			case s.chunks <- codexPreflightChunk{err: err}:
			case <-s.stop:
			}
			return
		}
	}
}

func (s *codexPreflightStream) Read(p []byte) (int, error) {
	for len(s.current) == 0 {
		if s.terminal != nil {
			return 0, s.terminal
		}
		chunk, ok := <-s.chunks
		if !ok {
			s.terminal = io.EOF
			continue
		}
		if chunk.err != nil {
			s.terminal = chunk.err
			continue
		}
		s.current = chunk.data
	}

	n := copy(p, s.current)
	s.current = s.current[n:]
	return n, nil
}

func (s *codexPreflightStream) Close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.stop)
		err = s.source.Close()
	})
	return err
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func bufferCodexErrorResponse(ctx context.Context, resp *xrequest.Response, providerName string) error {
	if resp == nil || resp.RawResponse == nil || resp.RawResponse.Body == nil {
		return nil
	}

	startedAt := time.Now()
	originalBody := resp.RawResponse.Body
	buffer := &lockedBuffer{}
	done := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(buffer, io.LimitReader(originalBody, codexErrorBodyMaxBytes+1))
		done <- copyErr
	}()

	result := "normal"
	var readErr error
	timer := time.NewTimer(codexResponsePreflightTimeout)
	defer timer.Stop()
	select {
	case readErr = <-done:
	case <-timer.C:
		result = "timeout_truncated"
		_ = originalBody.Close()
	case <-ctx.Done():
		result = "client_canceled"
		_ = originalBody.Close()
		readErr = ctx.Err()
	}

	body := buffer.Bytes()
	if len(body) > codexErrorBodyMaxBytes {
		body = body[:codexErrorBodyMaxBytes]
		result = "size_truncated"
		_ = originalBody.Close()
	} else if result == "normal" {
		_ = originalBody.Close()
	}
	resp.RawResponse.Body = io.NopCloser(bytes.NewReader(body))
	resp.RawResponse.ContentLength = int64(len(body))
	resp.RawResponse.Header.Del("Content-Length")

	logCodexPreflight(providerName, "error_body", result, startedAt, time.Time{}, len(body))
	if readErr != nil && result == "normal" {
		return fmt.Errorf("read codex error response: %w", readErr)
	}
	return readErr
}

type codexHistorySanitizeCacheEntry struct {
	markedAt time.Time
	plan     *codexProviderHistorySanitizePlan
}

func (prs *ProviderRelayService) postCodexResponsesRequestWithCapacityPreflight(
	ctx context.Context,
	targetURL string,
	query map[string]string,
	headers map[string]string,
	body []byte,
	isStream bool,
	providerName, effectiveModel string,
	attempt *codexHistoryAttempt,
) (*xrequest.Response, error) {
	// 每次上游发送都先检查容量与模型，避免历史或 namespace 兼容逻辑在同一渠道重发。
	post := func(headers map[string]string, body []byte) (*xrequest.Response, error) {
		resp, err := prs.postCodexResponsesRequest(ctx, targetURL, query, headers, body, providerName)
		if err != nil || resp == nil {
			return resp, err
		}
		err = codexResponsePreflightFailure(ctx, resp, isStream, providerName, effectiveModel, prs.appSettings.CodexCapacityPreflightMaxWait())
		if err == nil {
			return resp, nil
		}
		var capacityErr *codexProviderCapacityError
		var subErr *codexModelSubstitutedError
		if errors.As(err, &capacityErr) {
			logCodexCapacityFailure(providerName, capacityErr)
		} else if errors.As(err, &subErr) {
			fmt.Printf(
				"[Codex Relay] provider=%s semantic_failure=model_substituted requested=%s response=%s limit_name=%s status=%d\n",
				providerName,
				subErr.RequestedModel,
				subErr.ResponseModel,
				subErr.LimitName,
				subErr.StatusCode,
			)
		} else {
			return resp, err
		}
		if resp.RawResponse != nil && resp.RawResponse.Body != nil {
			_ = resp.RawResponse.Body.Close()
		}
		return nil, err
	}
	if !isResponsesTargetURL(targetURL) {
		return post(headers, body)
	}
	return prs.postCodexResponsesRequestWithHistoryFallback(ctx, targetURL, post, headers, body, isStream, providerName, attempt)
}

type codexPreflightPost func(headers map[string]string, body []byte) (*xrequest.Response, error)

func (prs *ProviderRelayService) postCodexResponsesRequestWithHistoryFallback(
	ctx context.Context,
	targetURL string,
	post codexPreflightPost,
	headers map[string]string,
	body []byte,
	isStream bool,
	providerName string,
	attempt *codexHistoryAttempt,
) (*xrequest.Response, error) {
	compatibilityKey := newCodexProviderCompatibilityKey(providerName, targetURL)
	strippedBody, removableNamespaces, stripErr := stripCodexInputNamespaces(body)
	canStripInputNamespaces := stripErr == nil && removableNamespaces > 0
	namespaceStripped := false
	if canStripInputNamespaces && prs.codexProviderRejectsInputNamespace(compatibilityKey) {
		body = strippedBody
		headers = cloneMap(headers)
		deleteHeaderCaseInsensitive(headers, "content-length")
		namespaceStripped = true
		logCodexInputNamespaceSanitize(providerName, "cached", removableNamespaces)
	}

	resp, err := prs.postCodexResponsesRequestWithProviderHistoryFallback(
		ctx,
		post,
		headers,
		body,
		isStream,
		providerName,
		attempt,
	)
	if err != nil || resp == nil || resp.StatusCode() == http.StatusTooManyRequests || namespaceStripped || !canStripInputNamespaces {
		return resp, err
	}
	retryNamespace, inspectErr := codexResponseNeedsInputNamespaceFallback(ctx, resp, isStream, providerName)
	if inspectErr != nil {
		return resp, inspectErr
	}
	if !retryNamespace {
		return resp, nil
	}
	if resp.RawResponse != nil && resp.RawResponse.Body != nil {
		_ = resp.RawResponse.Body.Close()
	}
	prs.rememberCodexProviderRejectsInputNamespace(compatibilityKey)
	retryHeaders := cloneMap(headers)
	deleteHeaderCaseInsensitive(retryHeaders, "content-length")
	logCodexInputNamespaceSanitize(providerName, "retry", removableNamespaces)
	return prs.postCodexResponsesRequestWithProviderHistoryFallback(
		ctx,
		post,
		retryHeaders,
		strippedBody,
		isStream,
		providerName,
		attempt,
	)
}

func (prs *ProviderRelayService) postCodexResponsesRequestWithProviderHistoryFallback(
	ctx context.Context,
	post codexPreflightPost,
	headers map[string]string,
	body []byte,
	isStream bool,
	providerName string,
	attempt *codexHistoryAttempt,
) (*xrequest.Response, error) {
	if attempt != nil && (attempt.preSanitized || !attempt.inspectEmpty) {
		return post(headers, body)
	}
	currentPlan, sanitizeErr := buildCodexProviderHistorySanitizePlan(body)
	if sanitizeErr != nil {
		fmt.Printf("[WARN] Provider %s Codex 跨供应商历史检查失败，继续使用原请求: %v\n", providerName, sanitizeErr)
		return post(headers, body)
	}
	sanitizedBody, stats, sanitizeErr := sanitizeCodexProviderBoundHistoryWithPlan(body, currentPlan)
	if sanitizeErr != nil {
		fmt.Printf("[WARN] Provider %s Codex 跨供应商历史清理失败，继续使用原请求: %v\n", providerName, sanitizeErr)
		return post(headers, body)
	}
	if stats.Total() == 0 {
		return post(headers, body)
	}

	cacheKey := codexHistorySanitizeCacheKey(providerName, body)
	if attempt == nil || !attempt.preSanitized {
		if cachedPlan, ok := prs.cachedCodexHistorySanitizePlan(cacheKey); ok {
			cachedBody, cachedStats, cachedErr := sanitizeCodexProviderBoundHistoryWithPlan(body, cachedPlan)
			if cachedErr != nil {
				fmt.Printf("[WARN] Provider %s Codex 已缓存历史清理失败，继续检查原响应: %v\n", providerName, cachedErr)
			} else if cachedStats.Total() > 0 {
				sanitizedHeaders, removedHeaders := sanitizeCodexProviderBoundHeaders(headers)
				logCodexHistorySanitize(providerName, "cached", "", cachedStats, removedHeaders)
				return post(sanitizedHeaders, cachedBody)
			}
		}
	}

	resp, err := post(headers, body)
	if err != nil || resp == nil {
		return resp, err
	}
	status := resp.StatusCode()
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		if status == http.StatusTooManyRequests {
			return resp, nil
		}
		retry, reason, inspectErr := codexErrorResponseNeedsProviderHistoryFallback(resp)
		if inspectErr != nil {
			return resp, inspectErr
		}
		if !retry {
			return resp, nil
		}
		if resp.RawResponse != nil && resp.RawResponse.Body != nil {
			_ = resp.RawResponse.Body.Close()
		}
		prs.rememberCodexHistorySanitize(cacheKey, currentPlan)
		sanitizedHeaders, removedHeaders := sanitizeCodexProviderBoundHeaders(headers)
		logCodexHistorySanitize(providerName, "retry", reason, stats, removedHeaders)
		return post(sanitizedHeaders, sanitizedBody)
	}
	retry, reason, inspectErr := codexResponseNeedsProviderHistoryFallback(ctx, resp, isStream, providerName)
	if inspectErr != nil {
		return resp, inspectErr
	}
	if !retry {
		return resp, nil
	}
	if resp.RawResponse != nil && resp.RawResponse.Body != nil {
		_ = resp.RawResponse.Body.Close()
	}

	prs.rememberCodexHistorySanitize(cacheKey, currentPlan)
	sanitizedHeaders, removedHeaders := sanitizeCodexProviderBoundHeaders(headers)
	logCodexHistorySanitize(providerName, "retry", reason, stats, removedHeaders)
	return post(sanitizedHeaders, sanitizedBody)
}

var codexInputNamespaceErrorPathPattern = regexp.MustCompile(`(?i)input(?:\[[0-9]+\]|\.[0-9]+)\.namespace`)

func codexResponseNeedsInputNamespaceFallback(ctx context.Context, resp *xrequest.Response, requestedStream bool, providerName string) (bool, error) {
	if resp == nil || resp.RawResponse == nil {
		return false, nil
	}
	if codexResponsePreflightFailedOpen(resp) {
		return false, nil
	}
	status := resp.StatusCode()
	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		body, err := readCodexResponseBodyForInspection(resp)
		if err != nil {
			return false, err
		}
		return codexPayloadContainsUnknownInputNamespaceError(body), nil
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return false, nil
	}
	retry, _, err := inspectCodexResponsePreflight(
		ctx,
		resp,
		requestedStream,
		providerName,
		"input_namespace",
		func(payload []byte) (bool, bool, string) {
			return true, codexPayloadContainsUnknownInputNamespaceError(payload), "unknown_input_namespace"
		},
		func(body []byte) (bool, string, error) {
			return codexPayloadContainsUnknownInputNamespaceError(body), "unknown_input_namespace", nil
		},
		false,
		"",
	)
	return retry, err
}

func codexPayloadContainsUnknownInputNamespaceError(body []byte) bool {
	lower := strings.ToLower(string(body))
	unknownParameter := strings.Contains(lower, "unknown_parameter") ||
		strings.Contains(lower, "unknown parameter") ||
		strings.Contains(lower, "unrecognized parameter")
	return unknownParameter && codexInputNamespaceErrorPathPattern.Match(body)
}

func readCodexResponseBodyForInspection(resp *xrequest.Response) ([]byte, error) {
	if resp == nil || resp.RawResponse == nil || resp.RawResponse.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.RawResponse.Body, codexErrorBodyMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("inspect codex input namespace response: %w", err)
	}
	_ = resp.RawResponse.Body.Close()
	resp.RawResponse.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

type codexPreflightMode int

const (
	codexPreflightModeUnknown codexPreflightMode = iota
	codexPreflightModeJSON
	codexPreflightModeSSE
)

type codexSSEPreflightDecision func(payload []byte) (done bool, retry bool, reason string)
type codexJSONPreflightDecision func(body []byte) (retry bool, reason string, err error)

func inspectCodexResponsePreflight(
	ctx context.Context,
	resp *xrequest.Response,
	requestedStream bool,
	providerName string,
	stage string,
	inspectSSE codexSSEPreflightDecision,
	inspectJSON codexJSONPreflightDecision,
	eofSSERetry bool,
	eofSSEReason string,
	capacityMaxWait ...time.Duration,
) (bool, string, error) {
	if resp == nil || resp.RawResponse == nil || resp.RawResponse.Body == nil {
		return false, "", nil
	}
	if codexResponsePreflightFailedOpen(resp) && stage != "capacity" {
		return false, "", nil
	}

	startedAt := time.Now()
	stream := newCodexPreflightStream(resp.RawResponse.Body)
	prefix := make([]byte, 0, 32*1024)
	lineBuffer := make([]byte, 0, 8*1024)
	currentEventType := ""
	firstEventAt := time.Time{}
	sawOutput := false
	mode := codexPreflightModeUnknown
	defaultMode := codexPreflightModeUnknown
	contentType := strings.ToLower(resp.RawResponse.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") {
		defaultMode = codexPreflightModeSSE
	} else if strings.Contains(contentType, "application/json") || strings.Contains(contentType, "+json") {
		defaultMode = codexPreflightModeJSON
	} else if requestedStream {
		defaultMode = codexPreflightModeSSE
	}

	finishPassthrough := func(result string, failOpen bool) (bool, string, error) {
		attachCodexPreflightReplay(resp, prefix, stream, failOpen)
		logCodexPreflight(providerName, stage, result, startedAt, firstEventAt, len(prefix))
		return false, "", nil
	}
	finishDecision := func(retry bool, reason string) (bool, string, error) {
		if retry {
			_ = stream.Close()
			logCodexPreflight(providerName, stage, "matched", startedAt, firstEventAt, len(prefix))
			return true, reason, nil
		}
		return finishPassthrough("normal", false)
	}
	inspectBufferedCapacity := func() (bool, string, error) {
		if stage != "capacity" || inspectJSON == nil {
			return false, "", nil
		}
		if retry, reason, err := inspectJSON(prefix); err != nil || retry {
			return retry, reason, err
		}
		// The timer can fire while the final SSE data line is still buffered
		// (or contains truncated JSON). Apply a conservative textual fallback
		// requiring an explicit failure marker before classifying capacity.
		lower := strings.ToLower(string(prefix))
		normalized := strings.Join(strings.Fields(lower), " ")
		if (strings.Contains(normalized, "response.failed") || strings.Contains(normalized, `"status":"failed"`) || strings.Contains(normalized, `"code":"model_at_capacity"`)) &&
			isCodexCapacityMessage(normalized) {
			return true, "model_at_capacity", nil
		}
		return false, "", nil
	}
	inspectSSELine := func(line []byte) (bool, bool, string) {
		trimmedLine := strings.TrimSpace(string(line))
		if strings.HasPrefix(strings.ToLower(trimmedLine), "event:") {
			currentEventType = strings.TrimSpace(trimmedLine[len("event:"):])
			return false, false, ""
		}
		payload, isData := codexSSEDataPayload(line)
		if !isData {
			if trimmedLine == "" {
				currentEventType = ""
			}
			return false, false, ""
		}
		if firstEventAt.IsZero() {
			firstEventAt = time.Now()
			markCodexPreflightFirstEvent(ctx)
		}
		if inspectSSE == nil {
			return false, false, ""
		}
		if codexPayloadHasOutput(payload) || codexSSEEventHasOutput(currentEventType) {
			sawOutput = true
		}
		done, retry, reason := inspectSSE(payload)
		if done {
			return done, retry, reason
		}
		// Some gateways put the event name in the SSE envelope but omit the
		// corresponding type in the JSON data payload. Recognize only actual
		// delta events as output; output_item/content_part added events remain
		// metadata so a later response.failed event can still be detected.
		if codexSSEEventHasOutput(currentEventType) {
			return true, false, ""
		}
		return false, false, ""
	}

	preflightTimeout := codexResponsePreflightTimeout
	if stage == "capacity" {
		// Capacity failures often arrive after several metadata events. Allow
		// repeated bounded waits (8x the normal preflight window) while no
		// actual output has appeared, so a late response.failed event can still
		// trigger provider retry without delaying ordinary streams past their
		// first delta.
		preflightTimeout *= 8
		if len(capacityMaxWait) > 0 && capacityMaxWait[0] > 0 {
			preflightTimeout = capacityMaxWait[0]
		}
	}
	timer := time.NewTimer(codexResponsePreflightTimeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = stream.Close()
			replaceCodexResponseBody(resp, prefix)
			logCodexPreflight(providerName, stage, "client_canceled", startedAt, firstEventAt, len(prefix))
			return false, "", ctx.Err()
		case <-timer.C:
			if stage == "capacity" && !sawOutput {
				elapsed := time.Since(startedAt)
				if elapsed < preflightTimeout {
					remaining := preflightTimeout - elapsed
					if remaining > codexResponsePreflightTimeout {
						remaining = codexResponsePreflightTimeout
					}
					timer.Reset(remaining)
					continue
				}
			}
			// A slow upstream may have already delivered a complete capacity
			// error event before the bounded preflight timer fired. Inspect the
			// buffered prefix once more instead of fail-opening that error as a
			// successful HTTP 200 stream.
			if retry, reason, inspectErr := inspectBufferedCapacity(); inspectErr != nil {
				_ = stream.Close()
				replaceCodexResponseBody(resp, prefix)
				logCodexPreflight(providerName, stage, "inspect_error", startedAt, firstEventAt, len(prefix))
				return false, "", inspectErr
			} else if retry {
				return finishDecision(true, reason)
			}
			return finishPassthrough("timeout_passthrough", true)
		case chunk, ok := <-stream.chunks:
			if !ok {
				chunk.err = io.EOF
			}
			if len(chunk.data) > 0 {
				prefix = append(prefix, chunk.data...)
				if mode == codexPreflightModeUnknown {
					mode = sniffCodexPreflightMode(prefix, defaultMode)
					normalizeCodexPreflightContentType(resp, mode)
				}
				if mode == codexPreflightModeSSE {
					lineBuffer = append(lineBuffer, chunk.data...)
					for {
						lineEnd := bytes.IndexByte(lineBuffer, '\n')
						if lineEnd < 0 {
							break
						}
						line := lineBuffer[:lineEnd+1]
						lineBuffer = lineBuffer[lineEnd+1:]
						done, retry, reason := inspectSSELine(line)
						if done {
							return finishDecision(retry, reason)
						}
					}
				}
				if len(prefix) >= codexHistoryPreflightMaxBytes {
					if retry, reason, inspectErr := inspectBufferedCapacity(); inspectErr != nil {
						_ = stream.Close()
						replaceCodexResponseBody(resp, prefix)
						logCodexPreflight(providerName, stage, "inspect_error", startedAt, firstEventAt, len(prefix))
						return false, "", inspectErr
					} else if retry {
						return finishDecision(true, reason)
					}
					return finishPassthrough("size_passthrough", true)
				}
			}
			if chunk.err == nil {
				continue
			}
			if !errors.Is(chunk.err, io.EOF) {
				_ = stream.Close()
				replaceCodexResponseBody(resp, prefix)
				logCodexPreflight(providerName, stage, "read_error", startedAt, firstEventAt, len(prefix))
				return false, "", fmt.Errorf("inspect codex response preflight: %w", chunk.err)
			}
			if mode == codexPreflightModeUnknown {
				mode = defaultMode
			}
			if mode == codexPreflightModeSSE && len(lineBuffer) > 0 {
				done, retry, reason := inspectSSELine(lineBuffer)
				if done {
					return finishDecision(retry, reason)
				}
			}

			switch mode {
			case codexPreflightModeJSON:
				if inspectJSON == nil {
					return finishDecision(false, "")
				}
				retry, reason, inspectErr := inspectJSON(prefix)
				if inspectErr != nil {
					_ = stream.Close()
					replaceCodexResponseBody(resp, prefix)
					logCodexPreflight(providerName, stage, "inspect_error", startedAt, firstEventAt, len(prefix))
					return false, "", inspectErr
				}
				return finishDecision(retry, reason)
			case codexPreflightModeSSE:
				return finishDecision(eofSSERetry, eofSSEReason)
			default:
				return finishDecision(false, "")
			}
		}
	}
}

func sniffCodexPreflightMode(prefix []byte, fallback codexPreflightMode) codexPreflightMode {
	for _, value := range prefix {
		if isJSONWhitespace(value) {
			continue
		}
		switch value {
		case '{', '[':
			return codexPreflightModeJSON
		case ':', 'd', 'e', 'i', 'r':
			return codexPreflightModeSSE
		default:
			return fallback
		}
	}
	return codexPreflightModeUnknown
}

func normalizeCodexPreflightContentType(resp *xrequest.Response, mode codexPreflightMode) {
	if resp == nil || resp.RawResponse == nil {
		return
	}
	if resp.RawResponse.Header == nil {
		resp.RawResponse.Header = make(http.Header)
	}
	switch mode {
	case codexPreflightModeJSON:
		resp.RawResponse.Header.Set("Content-Type", "application/json")
	case codexPreflightModeSSE:
		resp.RawResponse.Header.Set("Content-Type", "text/event-stream")
	}
}

func codexSSEDataPayload(line []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil, false
	}
	return bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:"))), true
}

func attachCodexPreflightReplay(resp *xrequest.Response, prefix []byte, stream *codexPreflightStream, failOpen bool) {
	if resp == nil || resp.RawResponse == nil {
		_ = stream.Close()
		return
	}
	resp.RawResponse.Body = &replayResponseBody{
		Reader:   io.MultiReader(bytes.NewReader(append([]byte(nil), prefix...)), stream),
		Closer:   stream,
		failOpen: failOpen,
	}
}

func replaceCodexResponseBody(resp *xrequest.Response, body []byte) {
	if resp == nil || resp.RawResponse == nil {
		return
	}
	resp.RawResponse.Body = io.NopCloser(bytes.NewReader(append([]byte(nil), body...)))
	resp.RawResponse.ContentLength = int64(len(body))
	resp.RawResponse.Header.Del("Content-Length")
}

func codexResponsePreflightFailedOpen(resp *xrequest.Response) bool {
	if resp == nil || resp.RawResponse == nil || resp.RawResponse.Body == nil {
		return false
	}
	return codexBodyPreflightFailedOpen(resp.RawResponse.Body)
}

func codexBodyPreflightFailedOpen(body io.Closer) bool {
	if marker, ok := body.(interface{ codexPreflightFailedOpen() bool }); ok && marker.codexPreflightFailedOpen() {
		return true
	}
	if buffered, ok := body.(*bufferedResponseBody); ok {
		return codexBodyPreflightFailedOpen(buffered.Closer)
	}
	return false
}

func logCodexPreflight(providerName, stage, result string, startedAt, firstEventAt time.Time, size int) {
	firstEventMs := float64(-1)
	if !firstEventAt.IsZero() {
		firstEventMs = float64(firstEventAt.Sub(startedAt).Microseconds()) / 1000
	}
	fmt.Printf(
		"[Codex Preflight] provider=%s stage=%s preflight_ms=%.1f first_event_ms=%.1f result=%s bytes=%d\n",
		providerName,
		stage,
		float64(time.Since(startedAt).Microseconds())/1000,
		firstEventMs,
		result,
		size,
	)
}

func logCodexInputNamespaceSanitize(providerName, action string, removed int) {
	fmt.Printf(
		"[Codex Input Namespace] Provider=%s action=%s removed=%d\n",
		providerName,
		action,
		removed,
	)
}

func codexErrorResponseNeedsProviderHistoryFallback(resp *xrequest.Response) (bool, string, error) {
	if resp == nil || resp.RawResponse == nil {
		return false, "", nil
	}
	body, err := readCodexResponseBodyForInspection(resp)
	if err != nil {
		return false, "", err
	}
	if !codexPayloadContainsEncryptedHistoryError(body) {
		return false, "", nil
	}
	return true, "encrypted_history_error", nil
}

func codexPayloadContainsEncryptedHistoryError(body []byte) bool {
	lower := strings.ToLower(string(body))
	if !strings.Contains(lower, "encrypted") {
		return false
	}
	return strings.Contains(lower, "decrypt") || strings.Contains(lower, "decoded") || strings.Contains(lower, "decode")
}

func sanitizeCodexProviderBoundHeaders(headers map[string]string) (map[string]string, int) {
	sanitized := cloneMap(headers)
	removed := 0
	for key := range sanitized {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "session_id", "thread_id", "x-client-request-id", "x-codex-turn-metadata",
			"x-codex-turn-state", "cookie", "x-codex-window-id", "openai-conversation-id", "content-length":
			delete(sanitized, key)
			removed++
		}
	}
	return sanitized, removed
}

func logCodexHistorySanitize(providerName, action, reason string, stats CodexProviderHistorySanitizeStats, removedHeaders int) {
	fmt.Printf(
		"[Codex Provider History] Provider=%s action=%s reason=%s removed_items=%d removed_content_parts=%d removed_item_ids=%d removed_top_level_refs=%d removed_headers=%d\n",
		providerName,
		action,
		reason,
		stats.RemovedItems,
		stats.RemovedContentParts,
		stats.RemovedItemIDs,
		stats.RemovedTopLevelRefs,
		removedHeaders,
	)
}

func codexHistorySanitizeCacheKey(providerName string, body []byte) string {
	sessionKey, ok := codexSessionKeyFromRequest(body, nil)
	if !ok {
		return ""
	}
	return providerName + "\x00" + string(sessionKey[:])
}

func (prs *ProviderRelayService) cachedCodexHistorySanitizePlan(cacheKey string) (*codexProviderHistorySanitizePlan, bool) {
	if cacheKey == "" {
		return nil, false
	}
	prs.codexHistoryMu.Lock()
	defer prs.codexHistoryMu.Unlock()
	entry, ok := prs.codexHistorySanitize[cacheKey]
	if !ok {
		return nil, false
	}
	if time.Since(entry.markedAt) >= codexHistorySanitizeCacheTTL {
		delete(prs.codexHistorySanitize, cacheKey)
		return nil, false
	}
	entry.markedAt = time.Now()
	prs.codexHistorySanitize[cacheKey] = entry
	return entry.plan, true
}

func (prs *ProviderRelayService) rememberCodexHistorySanitize(cacheKey string, plan *codexProviderHistorySanitizePlan) {
	if cacheKey == "" || plan == nil {
		return
	}
	prs.codexHistoryMu.Lock()
	defer prs.codexHistoryMu.Unlock()
	if prs.codexHistorySanitize == nil {
		prs.codexHistorySanitize = make(map[string]codexHistorySanitizeCacheEntry)
	}
	now := time.Now()
	if len(prs.codexHistorySanitize) >= codexHistorySanitizeCacheMax {
		for key, entry := range prs.codexHistorySanitize {
			if now.Sub(entry.markedAt) >= codexHistorySanitizeCacheTTL {
				delete(prs.codexHistorySanitize, key)
			}
		}
		if len(prs.codexHistorySanitize) >= codexHistorySanitizeCacheMax {
			for key := range prs.codexHistorySanitize {
				delete(prs.codexHistorySanitize, key)
				break
			}
		}
	}
	prs.codexHistorySanitize[cacheKey] = codexHistorySanitizeCacheEntry{markedAt: now, plan: plan}
}

func codexResponseNeedsProviderHistoryFallback(ctx context.Context, resp *xrequest.Response, requestedStream bool, providerName string) (bool, string, error) {
	if resp == nil || resp.RawResponse == nil {
		return false, "", nil
	}
	if codexResponsePreflightFailedOpen(resp) {
		return false, "", nil
	}
	return inspectCodexResponsePreflight(
		ctx,
		resp,
		requestedStream,
		providerName,
		"provider_history",
		func(payload []byte) (bool, bool, string) {
			if !gjson.ValidBytes(payload) {
				return false, false, ""
			}
			if codexPayloadHasOutput(payload) {
				return true, false, ""
			}
			terminal, retry, reason := codexPayloadProviderHistoryDecision(payload)
			return terminal, retry, reason
		},
		codexJSONNeedsProviderHistoryFallback,
		true,
		"stream_without_output",
	)
}

func codexResponseCapacityFailure(ctx context.Context, resp *xrequest.Response, requestedStream bool, providerName string, capacityMaxWait ...time.Duration) (*codexProviderCapacityError, error) {
	err := codexResponsePreflightFailure(ctx, resp, requestedStream, providerName, "", capacityMaxWait...)
	var capacityErr *codexProviderCapacityError
	if errors.As(err, &capacityErr) {
		return capacityErr, nil
	}
	return nil, err
}

func codexResponsePreflightFailure(ctx context.Context, resp *xrequest.Response, requestedStream bool, providerName, effectiveModel string, capacityMaxWait ...time.Duration) error {
	if resp == nil || resp.RawResponse == nil {
		return nil
	}
	status := resp.StatusCode()
	if status != 0 && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
		return nil
	}

	if status == 0 {
		status = http.StatusOK
	}
	model := codexModelSubstitutedError{RequestedModel: effectiveModel, StatusCode: status}
	var matched *codexProviderCapacityError
	retry, retryReason, inspectErr := inspectCodexResponsePreflight(
		ctx,
		resp,
		requestedStream,
		providerName,
		"capacity",
		func(payload []byte) (bool, bool, string) {
			if capacityErr := codexCapacityErrorFromPayload(payload); capacityErr != nil {
				matched = capacityErr
				return true, true, capacityErr.Code
			}
			// Some gateways put the capacity sentence directly in the SSE
			// data field instead of returning a JSON error object.
			if isCodexCapacityMessage(strings.ToLower(string(payload))) {
				matched = &codexProviderCapacityError{
					Code:    "model_at_capacity",
					Message: strings.TrimSpace(string(payload)),
				}
				return true, true, matched.Code
			}
			if !gjson.ValidBytes(payload) {
				return false, false, ""
			}
			if model.inspect(payload) {
				return true, true, "model_substituted"
			}
			if codexPayloadHasOutput(payload) {
				return true, false, ""
			}
			terminal, _, _ := codexPayloadProviderHistoryDecision(payload)
			return terminal, false, ""
		},
		func(body []byte) (bool, string, error) {
			matched = codexCapacityErrorFromResponseBody(body)
			if matched != nil {
				return true, matched.Code, nil
			}
			if gjson.ValidBytes(body) && model.inspect(body) {
				return true, "model_substituted", nil
			}
			return false, "", nil
		},
		false,
		"",
		capacityMaxWait...,
	)
	if inspectErr != nil {
		return inspectErr
	}
	if retry && retryReason == "model_substituted" && matched == nil {
		return &model
	}
	if retry && matched == nil && retryReason != "" {
		matched = &codexProviderCapacityError{Code: retryReason, Message: retryReason}
	}
	if !retry || matched == nil {
		return nil
	}
	matched.StatusCode = status
	return matched
}

func codexJSONNeedsProviderHistoryFallback(body []byte) (bool, string, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true, "empty_body", nil
	}
	if !gjson.ValidBytes(trimmed) {
		return false, "", nil
	}
	terminal, retry, reason := codexPayloadProviderHistoryDecision(trimmed)
	if terminal {
		return retry, reason, nil
	}
	return false, "", nil
}

func codexPayloadProviderHistoryDecision(payload []byte) (terminal bool, retry bool, reason string) {
	if codexCapacityErrorFromPayload(payload) != nil {
		return true, false, "capacity_failure"
	}
	eventType := gjson.GetBytes(payload, "type").String()
	status := gjson.GetBytes(payload, "response.status").String()
	if status == "" {
		status = gjson.GetBytes(payload, "status").String()
	}
	errorValue := gjson.GetBytes(payload, "response.error")
	if !errorValue.Exists() {
		errorValue = gjson.GetBytes(payload, "error")
	}
	hasError := errorValue.Exists() && errorValue.Raw != "" && errorValue.Raw != "null"

	if eventType == "error" || eventType == "response.failed" || status == "failed" || hasError {
		return true, true, "failed_terminal"
	}
	if eventType == "response.completed" || status == "completed" {
		if codexPayloadHasOutput(payload) || codexPayloadHasUsage(payload) {
			return true, false, ""
		}
		return true, true, "completed_without_output_or_usage"
	}
	if eventType == "response.incomplete" || status == "incomplete" {
		if codexPayloadHasOutput(payload) || codexPayloadHasUsage(payload) {
			return true, false, ""
		}
		return true, true, "incomplete_without_output_or_usage"
	}
	return false, false, ""
}

func codexCapacityErrorFromResponseBody(body []byte) *codexProviderCapacityError {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	if gjson.ValidBytes(trimmed) {
		return codexCapacityErrorFromPayload(trimmed)
	}
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		payload, isData := codexSSEDataPayload(line)
		if !isData {
			continue
		}
		if capacityErr := codexCapacityErrorFromPayload(payload); capacityErr != nil {
			return capacityErr
		}
		if isCodexCapacityMessage(strings.ToLower(string(payload))) {
			return &codexProviderCapacityError{
				Code:    "model_at_capacity",
				Message: strings.TrimSpace(string(payload)),
			}
		}
	}
	// A few OpenAI-compatible gateways collapse the error into a plain text
	// HTTP 200 body.  It cannot be an actual Responses/Chat completion when it
	// contains this unambiguous capacity message, so classify it too.
	if !bytes.Contains(trimmed, []byte("\n")) && !bytes.Contains(trimmed, []byte("\r")) &&
		!bytes.Contains(trimmed, []byte("data:")) &&
		isCodexCapacityMessage(strings.ToLower(string(trimmed))) {
		return &codexProviderCapacityError{
			Code:    "model_at_capacity",
			Message: strings.TrimSpace(string(trimmed)),
		}
	}
	return nil
}

func codexCapacityErrorFromPayload(payload []byte) *codexProviderCapacityError {
	if !gjson.ValidBytes(payload) {
		return nil
	}
	eventType := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "type").String()))
	status := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "response.status").String()))
	if status == "" {
		status = strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, "status").String()))
	}
	// Responses normally marks failures with response.failed/error or a
	// failed status.  Chat Completions providers sometimes return only an
	// {"error": ...} object, so allow an otherwise untyped error payload too.
	// Explicit successful terminal events must remain passthrough even if a
	// provider includes a stale error field.
	if eventType == "response.completed" || status == "completed" {
		return nil
	}
	if eventType != "response.failed" && eventType != "error" && status != "failed" &&
		!(eventType == "" && status == "") {
		return nil
	}

	for _, errorPath := range []string{"response.error", "error"} {
		code := strings.TrimSpace(gjson.GetBytes(payload, errorPath+".code").String())
		if isCodexCapacityErrorCode(code) {
			return &codexProviderCapacityError{
				Code:    code,
				Message: strings.TrimSpace(gjson.GetBytes(payload, errorPath+".message").String()),
			}
		}
		message := strings.ToLower(strings.TrimSpace(gjson.GetBytes(payload, errorPath+".message").String()))
		// 兜底：上游可能省略或更换错误码（如 OpenAI 原生 model_at_capacity 之外的变体），
		// 只要失败事件里出现容量文案且尚未产生任何输出，就按容量错误处理。
		if isCodexCapacityMessage(message) {
			if code == "" {
				code = "model_at_capacity"
			}
			return &codexProviderCapacityError{
				Code:    code,
				Message: strings.TrimSpace(gjson.GetBytes(payload, errorPath+".message").String()),
			}
		}
	}
	return nil
}

// codexCapacityErrorCodes 是已知的容量类错误码白名单。
var codexCapacityErrorCodes = map[string]bool{
	"server_is_overloaded": true,
	"slow_down":            true,
	// OpenAI 原生 Responses API 的容量错误码（new-api #6594 抓包样本）。
	"model_at_capacity": true,
}

func isCodexCapacityErrorCode(code string) bool {
	return codexCapacityErrorCodes[strings.ToLower(strings.TrimSpace(code))]
}

// isCodexCapacityMessage 按文案兜底识别容量错误。
// "selected model is at capacity. please try a different model."
func isCodexCapacityMessage(message string) bool {
	return message != "" && strings.Contains(message, "model is at capacity")
}

func sanitizeCodexCapacityLogMessage(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	const maxRunes = 256
	runes := []rune(message)
	if len(runes) > maxRunes {
		message = string(runes[:maxRunes]) + "..."
	}
	return message
}

func logCodexCapacityFailure(providerName string, capacityErr *codexProviderCapacityError) {
	if capacityErr == nil {
		return
	}
	fmt.Printf(
		"[Codex Relay] provider=%s semantic_failure=capacity code=%s status=%d message=%s\n",
		providerName,
		capacityErr.Code,
		capacityErr.StatusCode,
		sanitizeCodexCapacityLogMessage(capacityErr.Message),
	)
}

func codexPayloadHasOutput(payload []byte) bool {
	if gjson.GetBytes(payload, "response.output.#").Int() > 0 ||
		gjson.GetBytes(payload, "output.#").Int() > 0 ||
		// OpenAI Chat Completions chunks expose generated output under
		// choices rather than Responses' output/output_text fields. Treat
		// the first chunk as output so capacity preflight does not buffer a
		// normal long-running chat stream until its timeout.
		gjson.GetBytes(payload, "choices.#").Int() > 0 ||
		strings.TrimSpace(gjson.GetBytes(payload, "delta").String()) != "" ||
		strings.TrimSpace(gjson.GetBytes(payload, "response.output_text").String()) != "" ||
		strings.TrimSpace(gjson.GetBytes(payload, "output_text").String()) != "" {
		return true
	}
	eventType := gjson.GetBytes(payload, "type").String()
	return strings.HasPrefix(eventType, "response.output_text.") ||
		strings.HasPrefix(eventType, "response.function_call_arguments.") ||
		strings.HasPrefix(eventType, "response.custom_tool_call_input.") ||
		strings.HasPrefix(eventType, "response.reasoning")
}

func codexSSEEventHasOutput(eventType string) bool {
	eventType = strings.ToLower(strings.TrimSpace(eventType))
	return strings.HasPrefix(eventType, "response.") && strings.HasSuffix(eventType, ".delta")
}

func codexPayloadHasUsage(payload []byte) bool {
	for _, prefix := range []string{"response.usage", "usage"} {
		if gjson.GetBytes(payload, prefix+".input_tokens").Int() != 0 ||
			gjson.GetBytes(payload, prefix+".output_tokens").Int() != 0 ||
			gjson.GetBytes(payload, prefix+".input_tokens_details.cached_tokens").Int() != 0 ||
			gjson.GetBytes(payload, prefix+".output_tokens_details.reasoning_tokens").Int() != 0 {
			return true
		}
	}
	return false
}

func isStreamResponse(resp *xrequest.Response, requestedStream bool) bool {
	if requestedStream {
		return true
	}
	if resp == nil || resp.RawResponse == nil {
		return false
	}
	return strings.Contains(strings.ToLower(resp.RawResponse.Header.Get("Content-Type")), "text/event-stream")
}

func isJSONResponse(resp *xrequest.Response) bool {
	if resp == nil || resp.RawResponse == nil {
		return false
	}
	contentType := strings.ToLower(resp.RawResponse.Header.Get("Content-Type"))
	return strings.Contains(contentType, "application/json") || strings.Contains(contentType, "+json")
}

type bufferedResponseBody struct {
	*bufio.Reader
	io.Closer
}

// detectAndNormalizeJSONResponse sniffs stream:true responses because some
// Responses-compatible providers label JSON fallbacks as SSE, or SSE as JSON.
// The buffered wrapper preserves every byte and closes the original body.
func detectAndNormalizeJSONResponse(resp *xrequest.Response, sniffBody bool) bool {
	if resp == nil || resp.RawResponse == nil {
		return false
	}
	if !sniffBody || resp.RawResponse.Body == nil {
		return isJSONResponse(resp)
	}

	originalBody := resp.RawResponse.Body
	reader := bufio.NewReader(originalBody)
	resp.RawResponse.Body = &bufferedResponseBody{Reader: reader, Closer: originalBody}

	for size := 1; size <= reader.Size(); size++ {
		prefix, _ := reader.Peek(size)
		if len(prefix) < size {
			return isJSONResponse(resp)
		}
		candidate := prefix[size-1]
		if isJSONWhitespace(candidate) {
			continue
		}
		if resp.RawResponse.Header == nil {
			resp.RawResponse.Header = make(http.Header)
		}
		switch candidate {
		case '{', '[':
			resp.RawResponse.Header.Set("Content-Type", "application/json")
			return true
		case ':', 'd', 'e', 'i', 'r':
			// Valid SSE fields can start with a comment, data, event, id, or retry.
			resp.RawResponse.Header.Set("Content-Type", "text/event-stream")
			return false
		default:
			return isJSONResponse(resp)
		}
	}
	return isJSONResponse(resp)
}

func isJSONWhitespace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\r' || value == '\n'
}

func writeStreamingResponse(w http.ResponseWriter, resp *xrequest.Response, requestLog *ReqeustLog, start time.Time, hooks ...xrequest.ResponseHook) (int64, error) {
	if resp == nil || resp.RawResponse == nil {
		return 0, fmt.Errorf("empty upstream response")
	}

	raw := resp.RawResponse
	if raw.Body != nil {
		defer raw.Body.Close()
	}

	copyStreamingResponseHeaders(w.Header(), raw.Header)
	status := resp.StatusCode()
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)

	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}

	if raw.Body == nil {
		return 0, nil
	}

	reader := bufio.NewReader(raw.Body)
	totalBytes := int64(0)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			n, writeErr := writeStreamingLine(w, line, requestLog, start, hooks...)
			totalBytes += n
			if writeErr != nil {
				return totalBytes, writeErr
			}
		}

		if err != nil {
			if err == io.EOF {
				return totalBytes, nil
			}
			return totalBytes, fmt.Errorf("error streaming response: %w", err)
		}
	}
}

func writeStreamingLine(w http.ResponseWriter, line []byte, requestLog *ReqeustLog, start time.Time, hooks ...xrequest.ResponseHook) (int64, error) {
	originalLine := make([]byte, len(line))
	copy(originalLine, line)

	trimmedLine := bytes.TrimRight(line, "\n")
	outputLine := originalLine
	if len(bytes.TrimSpace(trimmedLine)) > 0 {
		flush := true
		processedLine := trimmedLine
		for _, hook := range hooks {
			flush, processedLine = hook(processedLine)
		}
		if !flush {
			return 0, nil
		}
		if len(bytes.TrimSpace(processedLine)) > 0 {
			markFirstTokenDuration(requestLog, start)
		}
		if bytes.HasSuffix(originalLine, []byte("\n")) {
			processedLine = append(processedLine, '\n')
		}
		outputLine = processedLine
	}

	n, err := w.Write(outputLine)
	if err != nil {
		return int64(n), fmt.Errorf("error writing streaming response: %w", err)
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	return int64(n), nil
}

func copyStreamingResponseHeaders(dst, src http.Header) {
	for key, values := range src {
		switch strings.ToLower(key) {
		case "content-length", "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
			"te", "trailer", "transfer-encoding", "upgrade":
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
	dst.Set("X-Accel-Buffering", "no")
	if dst.Get("Cache-Control") == "" {
		dst.Set("Cache-Control", "no-cache")
	}
}

func writeTransformedJSONResponse(w http.ResponseWriter, resp *xrequest.Response, requestLog *ReqeustLog) error {
	if resp == nil || resp.RawResponse == nil {
		return fmt.Errorf("empty upstream response")
	}

	transformedBody, err := ConvertOpenAIResponsesToAnthropic(resp.Bytes())
	if err != nil {
		return err
	}

	parseClaudeTokenUsage(string(transformedBody), requestLog)
	captureResponseModel(string(resp.Bytes()), requestLog)

	for key, values := range resp.Headers() {
		lowerKey := strings.ToLower(key)
		switch lowerKey {
		case "content-length", "content-encoding", "transfer-encoding", "connection":
			continue
		}
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Del("Content-Length")
	w.WriteHeader(resp.StatusCode())

	_, err = w.Write(transformedBody)
	return err
}

func writeCodexNamespaceJSONResponse(w http.ResponseWriter, resp *xrequest.Response, requestLog *ReqeustLog, providerName string) error {
	if resp == nil || resp.RawResponse == nil {
		return fmt.Errorf("empty upstream response")
	}

	body := resp.Bytes()
	rewrittenBody, modified, err := RewriteCodexMultiAgentResponse(body)
	if err != nil {
		fmt.Printf("[WARN] Provider %s Codex 多代理 namespace 响应改写失败，继续返回原响应: %v\n", providerName, err)
	} else if modified > 0 {
		body = rewrittenBody
		fmt.Printf("[Codex Multi-Agent Namespace] Provider=%s direction=agents->collaboration modified=%d\n", providerName, modified)
	}

	ClaudeCodeParseTokenUsageFromResponse(string(body), requestLog)
	diagnostics := codexStreamDiagnostics{}
	diagnostics.observePayload(body)
	diagnostics.LogZeroUsage(providerName, requestLog)
	for key, values := range resp.Headers() {
		lowerKey := strings.ToLower(key)
		switch lowerKey {
		case "content-length", "content-encoding", "transfer-encoding", "connection":
			continue
		}
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.Header().Del("Content-Length")
	status := resp.StatusCode()
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, err = w.Write(body)
	return err
}

// extractUpstreamError 从供应商响应中提取原始错误信息（最多 512 字节）
// truncateErrorMessage 截断错误摘要，避免超长错误体撑爆 request_log。
const requestLogErrorMessageMaxBytes = 512

func truncateErrorMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if len(msg) <= requestLogErrorMessageMaxBytes {
		return msg
	}
	return msg[:requestLogErrorMessageMaxBytes] + "..."
}

// setRequestLogError 记录失败请求的错误摘要（已截断），仅保留首个错误。
func setRequestLogError(log *ReqeustLog, msg string) {
	if log == nil {
		return
	}
	msg = truncateErrorMessage(msg)
	if msg == "" || log.ErrorMessage != "" {
		return
	}
	log.ErrorMessage = msg
}

func extractUpstreamError(resp *xrequest.Response) string {
	if resp == nil {
		return ""
	}
	// 优先尝试 String()（会自动解压 gzip 等）
	body := resp.String()
	// SSE 流式响应时 String() 返回空，回退到直接读取 RawResponse.Body（带超时防御）
	if body == "" && resp.RawResponse != nil && resp.RawResponse.Body != nil {
		done := make(chan []byte, 1)
		go func() {
			raw, err := io.ReadAll(io.LimitReader(resp.RawResponse.Body, 512))
			if err == nil {
				done <- raw
			} else {
				done <- nil
			}
		}()
		select {
		case raw := <-done:
			if raw != nil {
				body = string(raw)
			}
		case <-time.After(500 * time.Millisecond):
			// 超时放弃，关闭 Body 中断后台读取，避免 goroutine 泄漏
			resp.RawResponse.Body.Close()
		}
	}
	if body == "" {
		return ""
	}
	// 截断过长的错误信息
	if len(body) > 512 {
		body = body[:512] + "..."
	}
	return body
}

func cloneHeaders(header http.Header) map[string]string {
	cloned := make(map[string]string, len(header))
	for key, values := range header {
		if len(values) > 0 {
			cloned[key] = values[len(values)-1]
		}
	}
	return cloned
}

func deleteHeaderCaseInsensitive(headers map[string]string, target string) {
	for key := range headers {
		if strings.EqualFold(key, target) {
			delete(headers, key)
		}
	}
}

func removeInboundAuthHeaders(headers map[string]string) {
	deleteHeaderCaseInsensitive(headers, "authorization")
	deleteHeaderCaseInsensitive(headers, "x-api-key")
	deleteHeaderCaseInsensitive(headers, codexRelayKeyHeader)
}

func cloneMap(m map[string]string) map[string]string {
	cloned := make(map[string]string, len(m))
	for k, v := range m {
		cloned[k] = v
	}
	return cloned
}

func flattenQuery(values map[string][]string) map[string]string {
	query := make(map[string]string, len(values))
	for key, items := range values {
		if len(items) > 0 {
			query[key] = items[len(items)-1]
		}
	}
	return query
}

// ensureChatCompletionUsageOption asks OpenAI-compatible providers to append
// one final usage chunk for streamed Chat Completions. Existing stream_options
// are preserved and only include_usage is forced on.
func ensureChatCompletionUsageOption(body []byte) []byte {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return body
	}
	if stream, ok := root["stream"]; !ok || !gjson.ParseBytes(stream).Bool() {
		return body
	}
	options := make(map[string]json.RawMessage)
	if raw, ok := root["stream_options"]; ok && len(raw) > 0 && string(raw) != "null" {
		_ = json.Unmarshal(raw, &options)
	}
	options["include_usage"] = json.RawMessage("true")
	encodedOptions, err := json.Marshal(options)
	if err != nil {
		return body
	}
	root["stream_options"] = encodedOptions
	encoded, err := json.Marshal(root)
	if err != nil {
		return body
	}
	return encoded
}

// joinURL 拼接上游 URL，并规整 v1 段：最终路径恰好包含一个 v1。
// 规则：
//   - base 末尾的 /v1 段（可连续多个，大小写不敏感）先剥掉——用户把 APIURL
//     配成 https://host/v1 不会拼出 /v1/v1/...
//   - 端点若不带版本段（v1 / v1beta / v2 ...）且首段是已知 API 路由根
//     （responses / chat / messages / models / images / tasks ...），补上 /v1——
//     内部端点 /responses 发往上游时变成 /v1/responses
//   - 其他自定义路径（如 Azure 风格 /openai/deployments/...）原样保留
func joinURL(base string, endpoint string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	for {
		idx := strings.LastIndex(base, "/")
		if idx < 0 || !strings.EqualFold(base[idx+1:], "v1") {
			break
		}
		base = base[:idx]
	}

	endpoint = "/" + strings.TrimLeft(strings.TrimSpace(endpoint), "/")
	if !endpointHasVersionPrefix(endpoint) && endpointStartsWithAPIRoot(endpoint) {
		endpoint = "/v1" + endpoint
	}
	return base + endpoint
}

// endpointHasVersionPrefix 端点首段是否为版本段（v1 / v1beta / v2 ...）
func endpointHasVersionPrefix(endpoint string) bool {
	return isVersionSegment(firstPathSegment(endpoint))
}

// endpointStartsWithAPIRoot 端点首段是否为已知 API 路由根（这些端点标准上都挂在 /v1 下）
func endpointStartsWithAPIRoot(endpoint string) bool {
	switch strings.ToLower(firstPathSegment(endpoint)) {
	case "responses", "chat", "messages", "models", "images", "tasks",
		"completions", "embeddings", "count_tokens", "moderations":
		return true
	}
	return false
}

func firstPathSegment(endpoint string) string {
	seg := strings.TrimPrefix(strings.TrimLeft(endpoint, "/"), "/")
	if idx := strings.Index(seg, "/"); idx >= 0 {
		seg = seg[:idx]
	}
	return seg
}

// isVersionSegment 判断路径段是否形如 v1 / v1beta / v2（字母 v + 数字，可带字母后缀）
func isVersionSegment(seg string) bool {
	if len(seg) < 2 || (seg[0] != 'v' && seg[0] != 'V') {
		return false
	}
	hasDigit := false
	for i := 1; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= '0' && c <= '9':
			hasDigit = true
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			// 字母后缀（如 beta）合法，但必须已有数字在前（v1beta）
		default:
			return false
		}
	}
	return hasDigit
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func ensureRequestLogColumn(db *sql.DB, column string, definition string) error {
	query := fmt.Sprintf("SELECT COUNT(*) FROM pragma_table_info('request_log') WHERE name = '%s'", column)
	var count int
	if err := db.QueryRow(query).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		alter := fmt.Sprintf("ALTER TABLE request_log ADD COLUMN %s %s", column, definition)
		if _, err := db.Exec(alter); err != nil {
			return err
		}
	}
	return nil
}

func ensureRequestLogTable() error {
	db, err := xdb.DB("default")
	if err != nil {
		return err
	}
	return ensureRequestLogTableWithDB(db)
}

func ensureRequestLogTableWithDB(db *sql.DB) error {
	const createTableSQL = `CREATE TABLE IF NOT EXISTS request_log (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		platform TEXT,
		model TEXT,
		requested_model TEXT,
		response_model TEXT,
		relay_key_name TEXT,
		provider TEXT,
		relay_key_id TEXT,
		http_code INTEGER,
		input_tokens INTEGER,
		output_tokens INTEGER,
		cache_create_tokens INTEGER,
		cache_read_tokens INTEGER,
		reasoning_tokens INTEGER,
		is_stream INTEGER DEFAULT 0,
		duration_sec REAL DEFAULT 0,
		first_token_duration_sec REAL DEFAULT 0,
		client_ip TEXT,
		is_degraded INTEGER DEFAULT 0,
		resend_count INTEGER DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	)`

	if _, err := db.Exec(createTableSQL); err != nil {
		return err
	}

	requiredColumns := []struct {
		name       string
		definition string
	}{
		{name: "platform", definition: "TEXT"},
		{name: "model", definition: "TEXT"},
		{name: "requested_model", definition: "TEXT"},
		{name: "response_model", definition: "TEXT"},
		{name: "relay_key_name", definition: "TEXT"},
		{name: "provider", definition: "TEXT"},
		{name: "relay_key_id", definition: "TEXT"},
		{name: "http_code", definition: "INTEGER"},
		{name: "input_tokens", definition: "INTEGER DEFAULT 0"},
		{name: "output_tokens", definition: "INTEGER DEFAULT 0"},
		{name: "cache_create_tokens", definition: "INTEGER DEFAULT 0"},
		{name: "cache_read_tokens", definition: "INTEGER DEFAULT 0"},
		{name: "reasoning_tokens", definition: "INTEGER DEFAULT 0"},
		{name: "created_at", definition: "DATETIME DEFAULT CURRENT_TIMESTAMP"},
		{name: "is_stream", definition: "INTEGER DEFAULT 0"},
		{name: "duration_sec", definition: "REAL DEFAULT 0"},
		{name: "first_token_duration_sec", definition: "REAL DEFAULT 0"},
		{name: "client_ip", definition: "TEXT"},
		{name: "is_degraded", definition: "INTEGER DEFAULT 0"},
		{name: "resend_count", definition: "INTEGER DEFAULT 0"},
		{name: "error_message", definition: "TEXT"},
	}
	for _, column := range requiredColumns {
		if err := ensureRequestLogColumn(db, column.name, column.definition); err != nil {
			return err
		}
	}

	if err := ensureRequestLogIndexes(db); err != nil {
		return err
	}

	return nil
}

func ensureRequestLogIndexes(db *sql.DB) error {
	indexes := []string{
		`CREATE INDEX IF NOT EXISTS idx_request_log_created_at ON request_log(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_request_log_platform_created_at ON request_log(platform, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_request_log_platform_provider_id ON request_log(platform, provider, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_request_log_provider_id ON request_log(provider, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_request_log_relay_key_id ON request_log(relay_key_id, id DESC)`,
	}
	for _, query := range indexes {
		if _, err := db.Exec(query); err != nil {
			return fmt.Errorf("创建 request_log 索引失败: %w", err)
		}
	}
	return nil
}

// protocolConvertHook 协议转换 Hook：将上游 SSE 转换为 Anthropic SSE，并提取 usage
// 注意：xrequest 的 hook 是逐行回调（每次收到一行 SSE 数据）
func protocolConvertHook(converter SSEProtocolConverter, kind string, usage *ReqeustLog) func(data []byte) (bool, []byte) {
	return func(data []byte) (bool, []byte) {
		// xrequest 逐行回调，直接传给 ProcessLine
		line := string(data)
		parseEventPayload(line, captureResponseModel, usage)
		converted := converter.ProcessLine(line)

		// 如果没有输出，返回 flush=false 丢弃该行（避免写出空行）
		if converted == "" {
			return false, nil
		}

		// 从转换后的 Anthropic SSE 中提取 usage（使用现有解析器）
		parseEventPayload(converted, parseClaudeTokenUsage, usage)

		// 返回转换后的数据
		return true, []byte(converted)
	}
}

func ReqeustLogHook(c *gin.Context, kind string, usage *ReqeustLog) func(data []byte) (bool, []byte) { // SSE 钩子：累计字节和解析 token 用量
	return func(data []byte) (bool, []byte) {
		payload := strings.TrimSpace(string(data))

		parserFn := ClaudeCodeParseTokenUsageFromResponse
		switch kind {
		case "codex":
			parserFn = CodexParseTokenUsageFromResponse
		case "gemini":
			parserFn = GeminiParseTokenUsageFromResponse
		}
		parseEventPayload(payload, parserFn, usage)

		return true, data
	}
}

type codexStreamDiagnostics struct {
	lines        int
	dataEvents   int
	jsonEvents   int
	outputEvents int
	terminalType string
	status       string
}

func (diagnostics *codexStreamDiagnostics) Hook() xrequest.ResponseHook {
	return func(data []byte) (bool, []byte) {
		diagnostics.lines++
		line := bytes.TrimSpace(data)
		if !bytes.HasPrefix(line, []byte("data:")) {
			return true, data
		}
		diagnostics.dataEvents++
		diagnostics.observePayload(bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:"))))
		return true, data
	}
}

func (diagnostics *codexStreamDiagnostics) observePayload(payload []byte) {
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) || !gjson.ValidBytes(payload) {
		return
	}
	diagnostics.jsonEvents++
	eventType := gjson.GetBytes(payload, "type").String()
	if strings.HasPrefix(eventType, "response.output_") ||
		strings.HasPrefix(eventType, "response.content_part.") ||
		strings.HasPrefix(eventType, "response.reasoning") {
		diagnostics.outputEvents++
	}
	switch eventType {
	case "response.completed", "response.failed", "response.incomplete", "error":
		diagnostics.terminalType = eventType
	}
	if outputCount := int(gjson.GetBytes(payload, "response.output.#").Int()); outputCount > diagnostics.outputEvents {
		diagnostics.outputEvents = outputCount
	}
	if status := gjson.GetBytes(payload, "response.status").String(); status != "" {
		diagnostics.status = status
	} else if status := gjson.GetBytes(payload, "status").String(); status != "" {
		diagnostics.status = status
	}
}

func (diagnostics *codexStreamDiagnostics) LogZeroUsage(providerName string, usage *ReqeustLog) {
	if usage == nil || usage.InputTokens != 0 || usage.OutputTokens != 0 ||
		usage.CacheCreateTokens != 0 || usage.CacheReadTokens != 0 || usage.ReasoningTokens != 0 {
		return
	}
	fmt.Printf(
		"[WARN] Provider %s Codex namespace response usage=0 lines=%d data_events=%d json_events=%d output_events=%d terminal=%q status=%q\n",
		providerName,
		diagnostics.lines,
		diagnostics.dataEvents,
		diagnostics.jsonEvents,
		diagnostics.outputEvents,
		diagnostics.terminalType,
		diagnostics.status,
	)
}

func parseEventPayload(payload string, parser func(string, *ReqeustLog), usage *ReqeustLog) {
	lines := strings.Split(payload, "\n")
	foundData := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			foundData = true
			parser(strings.TrimSpace(strings.TrimPrefix(line, "data:")), usage)
		}
	}
	// Non-streaming responses are plain JSON rather than SSE records.
	if !foundData {
		trimmed := strings.TrimSpace(payload)
		if trimmed != "" {
			parser(trimmed, usage)
		}
	}
}

type ReqeustLog struct {
	ID                    int64   `json:"id"`
	Platform              string  `json:"platform"` // claude、codex 或 gemini
	Model                 string  `json:"model"`    // Model sent upstream (after mapping).
	RequestedModel        string  `json:"requested_model,omitempty"`
	ResponseModel         string  `json:"response_model,omitempty"`
	RelayKeyName          string  `json:"relay_key_name,omitempty"`
	Provider              string  `json:"provider"` // provider name
	RelayKeyID            string  `json:"relay_key_id,omitempty"`
	HttpCode              int     `json:"http_code"`
	InputTokens           int     `json:"input_tokens"`
	OutputTokens          int     `json:"output_tokens"`
	CacheCreateTokens     int     `json:"cache_create_tokens"`
	CacheReadTokens       int     `json:"cache_read_tokens"`
	ReasoningTokens       int     `json:"reasoning_tokens"`
	IsStream              bool    `json:"is_stream"`
	DurationSec           float64 `json:"duration_sec"`
	FirstTokenDurationSec float64 `json:"first_token_duration_sec"`
	ClientIP              string  `json:"client_ip"`
	CreatedAt             string  `json:"created_at"`
	IsDegraded            bool    `json:"is_degraded"`
	ResendCount           int     `json:"resend_count"`
	// ErrorMessage 失败请求的错误摘要（上游响应体或传输错误），最长 512 字节，
	// 供日志页点击行查看详情定位问题；成功请求为空。
	ErrorMessage    string  `json:"error_message,omitempty"`
	InputCost       float64 `json:"input_cost"`
	OutputCost      float64 `json:"output_cost"`
	ReasoningCost   float64 `json:"reasoning_cost"`
	CacheCreateCost float64 `json:"cache_create_cost"`
	CacheReadCost   float64 `json:"cache_read_cost"`
	Ephemeral5mCost float64 `json:"ephemeral_5m_cost"`
	Ephemeral1hCost float64 `json:"ephemeral_1h_cost"`
	TotalCost       float64 `json:"total_cost"`
	HasPricing      bool    `json:"has_pricing"`
	Status          string  `json:"status,omitempty"`
	ActiveRequestID int64   `json:"-"`
	SkipLog         bool    `json:"-"`

	// trace 指向本次请求的链路追踪上下文（不参与 DB/JSON 序列化），
	// 供 markFirstTokenDuration 记录首个写给客户端的字节时刻。
	trace *codexTrace `json:"-"`
}

func (usage *ReqeustLog) attachCodexTrace(trace *codexTrace) {
	if usage != nil {
		usage.trace = trace
	}
}

// claude code usage parser
func ClaudeCodeParseTokenUsageFromResponse(data string, usage *ReqeustLog) {
	if usage == nil {
		return
	}
	captureResponseModel(data, usage)
	parseClaudeTokenUsage(data, usage)
}

func parseClaudeTokenUsage(data string, usage *ReqeustLog) {
	if usage == nil {
		return
	}
	// Anthropic streams report cumulative usage: message_start carries the
	// initial totals and message_delta repeats them (plus final output_tokens).
	// Keep the largest observed value so each request is counted exactly once.
	for _, usagePath := range []string{"message.usage", "usage"} {
		value := gjson.Get(data, usagePath)
		if !value.Exists() || !value.IsObject() {
			continue
		}
		setMaxInt(&usage.InputTokens, int(value.Get("input_tokens").Int()))
		setMaxInt(&usage.OutputTokens, int(value.Get("output_tokens").Int()))
		setMaxInt(&usage.CacheCreateTokens, int(value.Get("cache_creation_input_tokens").Int()))
		cacheReadTokens := value.Get("cache_read_input_tokens").Int()
		if cacheReadTokens == 0 {
			cacheReadTokens = value.Get("input_tokens_details.cached_tokens").Int()
		}
		setMaxInt(&usage.CacheReadTokens, int(cacheReadTokens))
		setMaxInt(&usage.ReasoningTokens, int(value.Get("output_tokens_details.reasoning_tokens").Int()))
	}
}

// codex usage parser
func CodexParseTokenUsageFromResponse(data string, usage *ReqeustLog) {
	if usage == nil {
		return
	}
	captureResponseModel(data, usage)
	// Responses streams may emit cumulative usage more than once.  Always keep
	// the largest observed value so the final event is counted exactly once.
	usageCandidates := []string{"response.usage", "usage"}
	for _, usagePath := range usageCandidates {
		value := gjson.Get(data, usagePath)
		if !value.Exists() || !value.IsObject() {
			continue
		}
		setMaxInt(&usage.InputTokens, int(value.Get("input_tokens").Int()))
		setMaxInt(&usage.OutputTokens, int(value.Get("output_tokens").Int()))
		setMaxInt(&usage.CacheReadTokens, int(value.Get("input_tokens_details.cached_tokens").Int()))
		setMaxInt(&usage.CacheReadTokens, int(value.Get("input_tokens_details.cache_read_input_tokens").Int()))
		setMaxInt(&usage.CacheReadTokens, int(value.Get("cache_read_input_tokens").Int()))
		setMaxInt(&usage.CacheReadTokens, int(value.Get("cached_input_tokens").Int()))
		setMaxInt(&usage.ReasoningTokens, int(value.Get("output_tokens_details.reasoning_tokens").Int()))
		setMaxInt(&usage.ReasoningTokens, int(value.Get("reasoning_tokens").Int()))
	}
	// Some OpenAI-compatible Chat Completions providers expose usage with
	// prompt_tokens/completion_tokens instead of Responses names.
	chatUsage := gjson.Get(data, "usage")
	if chatUsage.Exists() && chatUsage.IsObject() {
		setMaxInt(&usage.InputTokens, int(chatUsage.Get("prompt_tokens").Int()))
		setMaxInt(&usage.OutputTokens, int(chatUsage.Get("completion_tokens").Int()))
		setMaxInt(&usage.CacheReadTokens, int(chatUsage.Get("prompt_tokens_details.cached_tokens").Int()))
		setMaxInt(&usage.CacheReadTokens, int(chatUsage.Get("cache_read_input_tokens").Int()))
		setMaxInt(&usage.ReasoningTokens, int(chatUsage.Get("completion_tokens_details.reasoning_tokens").Int()))
		setMaxInt(&usage.ReasoningTokens, int(chatUsage.Get("reasoning_tokens").Int()))
	}
}

func setMaxInt(dst *int, value int) {
	if dst != nil && value > *dst {
		*dst = value
	}
}

// gemini usage parser (流式响应专用)
// Gemini SSE 流中每个 chunk 都会携带完整的 usageMetadata，需取最大值而非累加
func GeminiParseTokenUsageFromResponse(data string, usage *ReqeustLog) {
	if usage == nil {
		return
	}
	captureResponseModel(data, usage)
	usageResult := gjson.Get(data, "usageMetadata")
	if !usageResult.Exists() {
		return
	}
	mergeGeminiUsageMetadata(usageResult, usage)
}

// mergeGeminiUsageMetadata 合并 Gemini usageMetadata 到 ReqeustLog（取最大值去重）
// Gemini 流式响应特点：每个 chunk 包含截止当前的累计用量，因此取最大值即可
func mergeGeminiUsageMetadata(usage gjson.Result, reqLog *ReqeustLog) {
	if !usage.Exists() || reqLog == nil {
		return
	}

	// 取最大值（流式响应中后续 chunk 包含前面的累计值）
	if v := int(usage.Get("promptTokenCount").Int()); v > reqLog.InputTokens {
		reqLog.InputTokens = v
	}
	if v := int(usage.Get("candidatesTokenCount").Int()); v > reqLog.OutputTokens {
		reqLog.OutputTokens = v
	}
	if v := int(usage.Get("cachedContentTokenCount").Int()); v > reqLog.CacheReadTokens {
		reqLog.CacheReadTokens = v
	}
	// Gemini thinking/reasoning tokens (thoughtsTokenCount)
	// 参考: https://ai.google.dev/gemini-api/docs/thinking
	if v := int(usage.Get("thoughtsTokenCount").Int()); v > reqLog.ReasoningTokens {
		reqLog.ReasoningTokens = v
	}

	// 若仅提供 totalTokenCount，按 total - input 估算输出 token
	total := usage.Get("totalTokenCount").Int()
	if total > 0 && reqLog.OutputTokens == 0 && reqLog.InputTokens > 0 && reqLog.InputTokens < int(total) {
		reqLog.OutputTokens = int(total) - reqLog.InputTokens
	}
}

// streamGeminiResponseWithHook 流式传输 Gemini 响应并通过 Hook 提取 token 用量
// 【修复】维护跨 chunk 缓冲，确保完整 SSE 事件解析
// Gemini SSE 格式: "data: {json}\n\n" 或 "data: [DONE]\n\n"
// stitcher 非 nil 时（provider 开启 fixFunctionCallFragments），先按事件粒度缝合
// 上游拆分的 functionCall 残片，再把缝合结果写给客户端。
// sanitize 为 true 时（上游为 SSE），剔除非 data 行（": ping" 心跳注释、event:/id:/retry:）
// 和 data: [DONE]：官方 genai SDK（Antigravity CLI 等）遇到这些行会直接报
// "iterateResponseStream: invalid stream chunk"。
// observation 非 nil 时（仅事件模式）记录是否出现 finishReason / 流内错误，用于截断检测。
type geminiStreamOptions struct {
	stitcher    *geminiFunctionCallStitcher
	sanitize    bool
	observation *geminiStreamObservation
}

// geminiStreamObservation 统计流式响应中的候选事件与终止标记
type geminiStreamObservation struct {
	candidateEvents int
	finished        bool
	errorMessage    string
}

// truncated 收到过候选事件但始终没有 finishReason：上游中途断流。
// 没有任何候选事件时 fail-open，避免对非常规网关误判。
func (o *geminiStreamObservation) truncated() bool {
	return o != nil && o.candidateEvents > 0 && !o.finished && o.errorMessage == ""
}

func (o *geminiStreamObservation) observe(event string) {
	if o == nil {
		return
	}
	for _, line := range strings.Split(event, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" || !gjson.Valid(data) {
			continue
		}
		if errValue := gjson.Get(data, "error"); errValue.Exists() && o.errorMessage == "" {
			o.errorMessage = errValue.Get("message").String()
			if o.errorMessage == "" {
				o.errorMessage = errValue.Raw
			}
		}
		candidates := gjson.Get(data, "candidates")
		if !candidates.IsArray() {
			continue
		}
		o.candidateEvents++
		candidates.ForEach(func(_, candidate gjson.Result) bool {
			if candidate.Get("finishReason").String() != "" {
				o.finished = true
			}
			return true
		})
		// promptFeedback.blockReason 也是正常终止（请求被安全策略拦截）
		if gjson.Get(data, "promptFeedback.blockReason").String() != "" {
			o.finished = true
		}
	}
}

func streamGeminiResponseWithHook(body io.Reader, writer io.Writer, requestLog *ReqeustLog, start time.Time, opts geminiStreamOptions) error {
	stitcher, sanitize := opts.stitcher, opts.sanitize
	buf := make([]byte, 8192)   // 增大缓冲区减少系统调用
	var lineBuf strings.Builder // 跨 chunk 行缓冲

	for {
		n, err := body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			markFirstTokenDuration(requestLog, start)
			if stitcher != nil || sanitize {
				// 事件模式：先按完整事件分割，清洗/缝合后再写
				for _, event := range extractGeminiSSEEvents(string(chunk), &lineBuf) {
					parseGeminiSSELine(event, requestLog)
					opts.observation.observe(event)
					if sanitize {
						event = sanitizeGeminiSSEEvent(event)
					}
					out := event
					if stitcher != nil && event != "" {
						out = stitcher.process(event)
					}
					if out == "" {
						continue
					}
					if _, writeErr := writer.Write([]byte(out)); writeErr != nil {
						return writeErr
					}
					if flusher, ok := writer.(http.Flusher); ok {
						flusher.Flush()
					}
				}
			} else {
				// 写入客户端（优先保证数据传输）
				if _, writeErr := writer.Write(chunk); writeErr != nil {
					return writeErr
				}
				// 如果是 http.Flusher，立即刷新
				if flusher, ok := writer.(http.Flusher); ok {
					flusher.Flush()
				}
				// 解析 SSE 数据提取 token 用量（使用缓冲处理跨 chunk 情况）
				parseGeminiSSEWithBuffer(string(chunk), &lineBuf, requestLog)
			}
		}
		if err != nil {
			if stitcher != nil || sanitize {
				// 流结束：扣留的残片原样放出，避免吞数据
				if pending := stitcher.flushPending(); pending != "" {
					if _, writeErr := writer.Write([]byte(pending)); writeErr != nil {
						return writeErr
					}
					if flusher, ok := writer.(http.Flusher); ok {
						flusher.Flush()
					}
				}
				// 残留的半截事件（无分隔符结尾）也补写出去
				if lineBuf.Len() > 0 {
					residual := lineBuf.String()
					parseGeminiSSELine(residual, requestLog)
					opts.observation.observe(residual)
					lineBuf.Reset()
					if sanitize {
						residual = sanitizeGeminiSSEEvent(residual)
					}
					out := stitcher.processResidual(residual)
					if out != "" {
						if _, writeErr := writer.Write([]byte(out)); writeErr != nil {
							return writeErr
						}
					}
				}
			} else if lineBuf.Len() > 0 {
				// 处理缓冲区残留数据
				parseGeminiSSELine(lineBuf.String(), requestLog)
				lineBuf.Reset()
			}
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

// extractGeminiSSEEvents 从 chunk 中提取完整 SSE 事件（含尾随分隔符），
// 未构成完整事件的尾部留在 lineBuf 中等待后续数据。
// 与 parseGeminiSSEWithBuffer 的分割逻辑一致：\n\n 或 \r\n\r\n 分隔。
func extractGeminiSSEEvents(chunk string, lineBuf *strings.Builder) []string {
	lineBuf.WriteString(chunk)
	content := lineBuf.String()

	var events []string
	for {
		idx := strings.Index(content, "\n\n")
		sepLen := 2
		// 两种分隔符可能混用，必须选择最早的边界，避免把后续事件并入本事件。
		if crlfIdx := strings.Index(content, "\r\n\r\n"); crlfIdx != -1 && (idx == -1 || crlfIdx < idx) {
			idx = crlfIdx
			sepLen = 4
		}
		if idx == -1 {
			break // 没有完整事件，等待更多数据
		}
		events = append(events, content[:idx+sepLen])
		content = content[idx+sepLen:]
	}

	lineBuf.Reset()
	lineBuf.WriteString(content)
	return events
}

// sanitizeGeminiSSEEvent 只保留事件中携带 JSON 载荷的 data: 行。
// 纯注释/心跳事件、仅含 [DONE] 的事件返回空串（整体丢弃）；
// 无需清洗时原样返回，保留上游的换行风格。
func sanitizeGeminiSSEEvent(event string) string {
	lines := strings.Split(event, "\n")
	kept := make([]string, 0, len(lines))
	dirty := false
	for _, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload != "" && payload != "[DONE]" {
				kept = append(kept, trimmed)
				continue
			}
		}
		dirty = true
	}
	if !dirty {
		return event
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "\n") + "\n\n"
}

// geminiFunctionCallStitcher 缝合上游拆分的流式 functionCall 残片。
//
// 背景：部分 OpenAI→Gemini 转换网关把一个 functionCall 拆成两个 SSE 事件：
//   - 残片A: {"functionCall":{"name":"run_command","args":{}}}    （name 非空，args 空）
//   - 残片B: {"functionCall":{"name":"","args":{"CommandLine":...}}}（name 空，args 完整）
//
// 严格校验参数的客户端（如 Antigravity CLI）收到残片A 即报 missing properties。
// 缝合策略：识别残片A 时扣住；下一个事件若是残片B 则合并成一个完整事件输出，
// 否则把残片A 原样放出再处理新事件（保守回退，不吞数据）。流结束时扣留内容原样放出。
type geminiFunctionCallStitcher struct {
	// pendingFragment 扣留的残片A 原始事件字节（含尾随分隔符）
	pendingFragment string
	// pendingName 残片A 的 functionCall name
	pendingName string
}

// stitchFragmentResult 描述单个事件的缝合判定结果
type stitchFragmentResult int

const (
	stitchNotFragment stitchFragmentResult = iota // 非残片形态（完整 fc / 文本 / 终止事件等）
	stitchFragmentA                               // 残片A：name 非空 + args 空
	stitchFragmentB                               // 残片B：name 空 + args 对象（无参数工具可为 {}）
)

// classifyGeminiFunctionCallEvent 判定事件是否为残片。
// 保守起见，仅当事件 data 载荷为合法 JSON、candidates 恰好 1 个、
// content.parts 恰好 1 个 part 且该 part 只含 functionCall 时才判定。
func classifyGeminiFunctionCallEvent(event string) stitchFragmentResult {
	data := geminiSSEEventData(event)
	if data == "" || !gjson.Valid(data) {
		return stitchNotFragment
	}
	candidates := gjson.Get(data, "candidates")
	if !candidates.IsArray() || len(candidates.Array()) != 1 {
		return stitchNotFragment
	}
	parts := gjson.Get(data, "candidates.0.content.parts")
	if len(parts.Array()) != 1 {
		return stitchNotFragment
	}
	fc := gjson.Get(data, "candidates.0.content.parts.0.functionCall")
	if !fc.Exists() || !fc.IsObject() {
		return stitchNotFragment
	}
	// part 内除 functionCall 外不应有其他键（text/thought 等）
	part := gjson.Get(data, "candidates.0.content.parts.0")
	partKeys := 0
	part.ForEach(func(key, _ gjson.Result) bool {
		partKeys++
		return partKeys <= 2 // 提前退出优化
	})
	if partKeys != 1 {
		return stitchNotFragment
	}

	name := fc.Get("name").String()
	args := fc.Get("args")
	hasArgs := args.Exists() && len(args.Map()) > 0

	if name != "" && !hasArgs {
		return stitchFragmentA
	}
	// 无参数工具的第二片也会携带空对象；仅接受明确的 args 对象，
	// 缺失、null 或其他类型仍透传。没有相邻残片A 时 process 不会合并。
	if name == "" && args.IsObject() {
		return stitchFragmentB
	}
	return stitchNotFragment
}

// geminiSSEEventData 从事件字节中提取首个 data: 行的载荷；非 data 行事件返回空串
func geminiSSEEventData(event string) string {
	for _, line := range strings.Split(event, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data != "" && data != "[DONE]" {
				return data
			}
			return ""
		}
	}
	return ""
}

// process 处理一个完整 SSE 事件（含尾随分隔符），返回写给客户端的字节（可能为空）。
// 返回空串表示本事件被扣留（等残片B）或被合并消化。
func (s *geminiFunctionCallStitcher) process(event string) string {
	switch classifyGeminiFunctionCallEvent(event) {
	case stitchFragmentA:
		// 新残片A 到来：若已有扣留的残片A，先把旧的放出（非预期形态，保守回退）
		out := ""
		if s.pendingFragment != "" {
			out = s.pendingFragment
		}
		s.pendingFragment = event
		s.pendingName = gjson.Get(geminiSSEEventData(event), "candidates.0.content.parts.0.functionCall.name").String()
		return out

	case stitchFragmentB:
		if s.pendingFragment != "" {
			// 合并：把残片A 的 name 写进残片B，只输出合并事件
			merged := s.mergeInto(event)
			s.pendingFragment = ""
			s.pendingName = ""
			return merged
		}
		return event

	default:
		// 非残片：先放出扣留的残片A（若有），再透传本事件
		out := s.pendingFragment
		s.pendingFragment = ""
		s.pendingName = ""
		if out != "" {
			return out + event
		}
		return event
	}
}

// mergeInto 把残片A 的 name 和调用 ID 合并进残片B。
// ID 冲突或合并失败时原样返回两个事件，避免误配调用或丢失内容。
func (s *geminiFunctionCallStitcher) mergeInto(fragmentB string) string {
	data := geminiSSEEventData(fragmentB)
	if data == "" {
		return s.pendingFragment + fragmentB
	}
	const idPath = "candidates.0.content.parts.0.functionCall.id"
	idA := gjson.Get(geminiSSEEventData(s.pendingFragment), idPath).String()
	idB := gjson.Get(data, idPath).String()
	if idA != "" && idB != "" && idA != idB {
		return s.pendingFragment + fragmentB
	}
	merged, err := sjson.Set(data, "candidates.0.content.parts.0.functionCall.name", s.pendingName)
	if err != nil {
		return s.pendingFragment + fragmentB
	}
	if idA != "" && idB == "" {
		merged, err = sjson.Set(merged, idPath, idA)
		if err != nil {
			return s.pendingFragment + fragmentB
		}
	}
	return "data: " + merged + "\n\n"
}

// processResidual 处理流末尾的半截事件（无分隔符）：直接与扣留内容拼接透传
func (s *geminiFunctionCallStitcher) processResidual(residual string) string {
	if s == nil {
		return residual
	}
	out := s.pendingFragment
	s.pendingFragment = ""
	s.pendingName = ""
	if out != "" {
		return out + residual
	}
	return residual
}

// flushPending 流结束时放出扣留的残片A（不吞数据）
func (s *geminiFunctionCallStitcher) flushPending() string {
	if s == nil {
		return ""
	}
	out := s.pendingFragment
	s.pendingFragment = ""
	s.pendingName = ""
	return out
}

// parseGeminiSSEWithBuffer 使用缓冲处理跨 chunk 的 SSE 事件
// 【修复】解决 JSON 被 TCP 分割到多个 chunk 导致解析失败的问题
func parseGeminiSSEWithBuffer(chunk string, lineBuf *strings.Builder, requestLog *ReqeustLog) {
	// 将当前 chunk 追加到缓冲
	lineBuf.WriteString(chunk)
	content := lineBuf.String()

	// 按双换行符分割完整的 SSE 事件
	// SSE 格式: "data: {...}\n\n" 或 "data: {...}\r\n\r\n"
	for {
		// 查找事件分隔符（双换行）
		idx := strings.Index(content, "\n\n")
		if idx == -1 {
			// 尝试 \r\n\r\n 分隔符
			idx = strings.Index(content, "\r\n\r\n")
			if idx == -1 {
				break // 没有完整事件，等待更多数据
			}
			idx += 4 // \r\n\r\n 长度
		} else {
			idx += 2 // \n\n 长度
		}

		// 提取完整事件
		event := content[:idx]
		content = content[idx:]

		// 解析事件中的 data 行
		parseGeminiSSELine(event, requestLog)
	}

	// 更新缓冲区为未处理的残留数据
	lineBuf.Reset()
	lineBuf.WriteString(content)
}

// parseGeminiSSELine 解析单个 SSE 事件提取 usageMetadata
// 同时提取上游 modelVersion，即使事件未携带 usageMetadata。
func parseGeminiSSELine(event string, requestLog *ReqeustLog) {
	lines := strings.Split(event, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" || data == "" {
			continue
		}
		// Skip events without usage or model metadata.
		if !strings.Contains(data, "usageMetadata") && !strings.Contains(data, "modelVersion") {
			continue
		}
		GeminiParseTokenUsageFromResponse(data, requestLog)
	}
}

// ReplaceModelInRequestBody 替换请求体中的模型名
// 使用 gjson + sjson 实现高性能 JSON 操作，避免完整反序列化
func ReplaceModelInRequestBody(bodyBytes []byte, newModel string) ([]byte, error) {
	// 检查请求体中是否存在 model 字段
	result := gjson.GetBytes(bodyBytes, "model")
	if !result.Exists() {
		return bodyBytes, fmt.Errorf("请求体中未找到 model 字段")
	}

	// 使用 sjson.SetBytes 替换模型名（高性能操作）
	modified, err := sjson.SetBytes(bodyBytes, "model", newModel)
	if err != nil {
		return bodyBytes, fmt.Errorf("替换模型名失败: %w", err)
	}

	return modified, nil
}

// upstreamStatusError 上游返回非 2xx 时的错误（Gemini / 图片转发共用），保留状态码和响应体，
// 便于调度层区分客户端请求错误（不计入拉黑）并在全部失败时把原始错误回给客户端。
type upstreamStatusError struct {
	StatusCode  int
	Body        string
	ContentType string
}

func (e *upstreamStatusError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
}

// isClientRequestError 请求本身有问题（参数/体积），换 provider 可能成功但不应计入 provider 失败。
// Google 对无效 API Key 也返回 400，这类属于 provider 配置问题，仍计入失败。
func (e *upstreamStatusError) isClientRequestError() bool {
	if e.StatusCode != http.StatusBadRequest && e.StatusCode != http.StatusRequestEntityTooLarge {
		return false
	}
	body := strings.ToLower(e.Body)
	for _, marker := range []string{"api_key_invalid", "api key not valid", "api key expired", "invalid api key", "invalid_api_key"} {
		if strings.Contains(body, marker) {
			return false
		}
	}
	return true
}

// geminiStatusText 返回 Google API 错误体中的 status 字段
func geminiStatusText(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		return "INTERNAL"
	}
}

// writeGeminiError 以 Google API 错误格式返回，genai SDK 可直接解析出 message
func writeGeminiError(c *gin.Context, code int, message string) {
	c.JSON(code, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
			"status":  geminiStatusText(code),
		},
	})
}

// writeGeminiFinalFailure 所有 provider 失败后的响应：最后一个错误是客户端请求错误时
// 原样返回上游状态码和响应体，让 CLI 看到真实原因；否则返回 502。
func writeGeminiFinalFailure(c *gin.Context, lastErr error, lastProvider string, totalAttempts int) {
	var statusErr *upstreamStatusError
	if errors.As(lastErr, &statusErr) && statusErr.isClientRequestError() && statusErr.Body != "" {
		contentType := statusErr.ContentType
		if contentType == "" {
			contentType = "application/json"
		}
		c.Data(statusErr.StatusCode, contentType, []byte(statusErr.Body))
		return
	}
	detail := "no provider attempted"
	if lastErr != nil {
		detail = lastErr.Error()
	}
	writeGeminiError(c, http.StatusBadGateway, fmt.Sprintf("all gemini providers failed (attempts: %d, last provider: %s): %s", totalAttempts, lastProvider, truncateErrorMessage(detail)))
}

// geminiProxyHandler 处理 Gemini API 请求（支持 Level 分组降级和黑名单）
func (prs *ProviderRelayService) geminiProxyHandler(apiVersion string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 获取完整路径（例如 /v1beta/models/gemini-2.5-pro:generateContent）
		fullPath := c.Param("any")
		endpoint := apiVersion + fullPath
		requestedModel := extractGeminiModelFromEndpoint(endpoint)
		c.Set(requestedModelContextKey, requestedModel)

		// 保留查询参数（如 ?alt=sse），但剔除客户端的 key=，避免 relay key 泄漏给上游
		query := c.Request.URL.RawQuery
		if values, err := url.ParseQuery(query); err == nil {
			values.Del("key")
			query = values.Encode()
		}
		if query != "" {
			endpoint = endpoint + "?" + query
		}

		fmt.Printf("[Gemini] 收到请求: %s\n", endpoint)

		// 读取请求体
		var bodyBytes []byte
		var peakBodyBytes int
		if c.Request.Body != nil {
			data, err := readHTTPRequestBody(c.Request)
			if err != nil {
				writeGeminiError(c, http.StatusBadRequest, "invalid request body")
				return
			}
			bodyBytes = data
			peakBodyBytes = len(bodyBytes)
			c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		}
		defer func() {
			bodyBytes = nil
			maybeReleaseLargePayloadMemory(peakBodyBytes)
		}()

		// 判断是否为流式请求
		isStream := strings.Contains(endpoint, ":streamGenerateContent") || strings.Contains(query, "alt=sse")

		// 加载 Gemini providers，并按 relay key 的供应商白名单过滤
		providers, ok := prs.geminiProvidersForRequest(c)
		if !ok {
			return
		}

		// 1. 过滤可用的 providers（启用 + BaseURL 配置 + 支持请求模型 + 未被拉黑）
		var activeProviders []GeminiProvider
		for _, p := range providers {
			if !p.Enabled || p.BaseURL == "" {
				continue
			}
			if requestedModel != "" && !p.IsModelSupported(requestedModel) {
				fmt.Printf("[Gemini] Provider %s 不支持模型 %s，已跳过\n", p.Name, requestedModel)
				continue
			}
			// 检查黑名单
			if isBlacklisted, until := prs.blacklistService.IsBlacklisted("gemini", p.Name); isBlacklisted {
				fmt.Printf("[Gemini] ⛔ Provider %s 已拉黑，过期时间: %v\n", p.Name, until.Format("15:04:05"))
				continue
			}
			// Level 默认值处理
			if p.Level <= 0 {
				p.Level = 1
			}
			activeProviders = append(activeProviders, p)
		}

		if len(activeProviders) == 0 {
			message := "no active gemini provider (all disabled or blacklisted)"
			if requestedModel != "" {
				message = fmt.Sprintf("no active gemini provider supports model %s (all disabled, blacklisted or not whitelisted)", requestedModel)
			}
			writeGeminiError(c, http.StatusNotFound, message)
			return
		}

		// 2. 按 Level 分组
		levelGroups := make(map[int][]GeminiProvider)
		for _, p := range activeProviders {
			levelGroups[p.Level] = append(levelGroups[p.Level], p)
		}

		// 获取排序后的 Level 列表
		var sortedLevels []int
		for level := range levelGroups {
			sortedLevels = append(sortedLevels, level)
		}
		sort.Ints(sortedLevels)

		fmt.Printf("[Gemini] 共 %d 个 Level 分组: %v\n", len(sortedLevels), sortedLevels)

		// 每次尝试独立记录 request_log（与 Claude/Codex 一致），失败的尝试也会落库
		attempt := func(provider *GeminiProvider) (bool, error, bool) {
			if provider != nil && provider.MaxConcurrency > 0 {
				release, _, err := prs.getConcurrencyLimiter().Acquire(c.Request.Context(), ProviderKindGemini, provider.asProvider())
				if err != nil {
					return false, err, false
				}
				defer release()
			}
			requestLog := newGeminiRequestLog(c, isStream)
			attemptStart := time.Now()
			activeRequestID := defaultActiveRequestTracker.Start(requestLog, attemptStart)
			requestLog.ActiveRequestID = activeRequestID
			defer func() {
				defer defaultActiveRequestTracker.Finish(activeRequestID)
				writeAttemptLog(requestLog, attemptStart)
			}()
			return prs.forwardGeminiRequest(c, provider, http.MethodPost, endpoint, bodyBytes, isStream, requestLog, attemptStart)
		}

		// 获取拉黑功能开关状态
		blacklistEnabled := prs.blacklistService.ShouldUseFixedMode()

		// 【拉黑模式】：同 Provider 重试直到被拉黑，然后切换到下一个 Provider
		if blacklistEnabled {
			// 缓存轮询设置（单次请求级别，避免重复读取配置文件）
			roundRobinSettingEnabled := prs.isRoundRobinSettingEnabled()
			if roundRobinSettingEnabled {
				fmt.Printf("[Gemini] 🔒 拉黑模式 + 轮询负载均衡\n")
			} else {
				fmt.Printf("[Gemini] 🔒 拉黑模式（顺序调度）\n")
			}

			// 获取重试配置
			retryConfig := prs.blacklistService.GetRetryConfig()
			maxRetryPerProvider := retryConfig.FailureThreshold
			retryWaitSeconds := retryConfig.RetryWaitSeconds
			fmt.Printf("[Gemini] 重试配置: 每 Provider 最多 %d 次重试，间隔 %d 秒\n",
				maxRetryPerProvider, retryWaitSeconds)

			var lastErr error
			var lastProvider string
			var lastConcurrencyErr *ProviderConcurrencyError
			nonConcurrencyAttempts := 0
			totalAttempts := 0

			// 遍历所有 Level 和 Provider
			for _, level := range sortedLevels {
				providersInLevel := levelGroups[level]

				// 如果启用轮询，对同 Level 的 providers 进行轮询排序
				if roundRobinSettingEnabled {
					providersInLevel = prs.roundRobinOrderGemini(level, providersInLevel)
				}

				fmt.Printf("[Gemini] === 尝试 Level %d（%d 个 provider）===\n", level, len(providersInLevel))

				for _, provider := range providersInLevel {
					// 检查是否已被拉黑（跳过已拉黑的 provider）
					if blacklisted, until := prs.blacklistService.IsBlacklisted("gemini", provider.Name); blacklisted {
						fmt.Printf("[Gemini] ⏭️ 跳过已拉黑的 Provider: %s (解禁时间: %v)\n", provider.Name, until)
						continue
					}

					// 同 Provider 内重试循环
					for retryCount := 0; retryCount < maxRetryPerProvider; retryCount++ {
						totalAttempts++

						// 再次检查是否已被拉黑（重试过程中可能被拉黑）
						if blacklisted, _ := prs.blacklistService.IsBlacklisted("gemini", provider.Name); blacklisted {
							fmt.Printf("[Gemini] 🚫 Provider %s 已被拉黑，切换到下一个\n", provider.Name)
							break
						}

						fmt.Printf("[Gemini] [拉黑模式] Provider: %s (Level %d) | 重试 %d/%d\n",
							provider.Name, level, retryCount+1, maxRetryPerProvider)

						ok, err, responseWritten := attempt(&provider)
						if ok {
							fmt.Printf("[Gemini] ✓ 成功: %s | 重试 %d 次\n", provider.Name, retryCount+1)
							_ = prs.blacklistService.RecordSuccess("gemini", provider.Name)
							prs.setLastUsedProvider("gemini", provider.Name)
							return
						}

						if cerr, abort := isProviderConcurrencyAbort(err); abort {
							fmt.Printf("[Gemini][Concurrency] 🛑 Provider %s 排队超时 (%.2fs, 上限=%d)，按 wait 策略直接返回 429\n",
								provider.Name, cerr.Waited.Seconds(), cerr.Limit)
							writeProviderConcurrencyExceeded(c, ProviderKindGemini, cerr)
							return
						}
						if cerr, failover := isProviderConcurrencyFailover(err); failover {
							fmt.Printf("[Gemini][Concurrency] ⏭️ Provider %s 已达最大并发 (%d, 策略=%s)，跳过并切换其他渠道（不计失败）\n",
								provider.Name, cerr.Limit, cerr.Overflow)
							lastConcurrencyErr = cerr
							break
						}

						// 客户端中断：不计入失败，也不再继续调度
						if errors.Is(err, errClientAbort) {
							fmt.Printf("[Gemini] 客户端中断，停止调度: %s\n", provider.Name)
							return
						}
						nonConcurrencyAttempts++

						// 【关键修复】如果响应已写入客户端，不能重试或降级，直接返回
						if responseWritten {
							fmt.Printf("[Gemini] ⚠️ 响应已部分写入，无法重试: %s | 错误: %v\n", provider.Name, err)
							_ = prs.blacklistService.RecordFailure("gemini", provider.Name)
							return
						}

						// 失败处理
						lastErr = err
						lastProvider = provider.Name

						fmt.Printf("[Gemini] ✗ 失败: %s | 重试 %d/%d | 错误: %v\n",
							provider.Name, retryCount+1, maxRetryPerProvider, err)

						// 客户端请求错误：同 provider 重试无意义，也不计入失败，直接换下一个
						var statusErr *upstreamStatusError
						if errors.As(err, &statusErr) && statusErr.isClientRequestError() {
							fmt.Printf("[Gemini] 请求被 %s 拒绝（HTTP %d），不计入失败，切换到下一个\n", provider.Name, statusErr.StatusCode)
							break
						}

						// 记录失败次数（可能触发拉黑）
						_ = prs.blacklistService.RecordFailure("gemini", provider.Name)

						// 检查是否刚被拉黑
						if blacklisted, _ := prs.blacklistService.IsBlacklisted("gemini", provider.Name); blacklisted {
							fmt.Printf("[Gemini] 🚫 Provider %s 达到失败阈值，已被拉黑，切换到下一个\n", provider.Name)
							break
						}

						// 等待后重试（除非是最后一次）
						if retryCount < maxRetryPerProvider-1 {
							fmt.Printf("[Gemini] ⏳ 等待 %d 秒后重试...\n", retryWaitSeconds)
							select {
							case <-c.Request.Context().Done():
								return
							case <-time.After(time.Duration(retryWaitSeconds) * time.Second):
							}
						}
					}
				}
			}

			if nonConcurrencyAttempts == 0 && lastConcurrencyErr != nil {
				writeProviderConcurrencyExceeded(c, ProviderKindGemini, lastConcurrencyErr)
				return
			}
			// 所有 Provider 都失败或被拉黑
			fmt.Printf("[Gemini] 💥 拉黑模式：所有 Provider 都失败或被拉黑（共尝试 %d 次）\n", totalAttempts)
			writeGeminiFinalFailure(c, lastErr, lastProvider, totalAttempts)
			return
		}

		// 【降级模式】：按 Level 顺序尝试所有 provider
		roundRobinEnabled := prs.isRoundRobinEnabled()
		if roundRobinEnabled {
			fmt.Printf("[Gemini] 🔄 降级模式 + 轮询负载均衡\n")
		} else {
			fmt.Printf("[Gemini] 🔄 降级模式（顺序降级）\n")
		}

		var lastErr error
		var lastProvider string
		var lastConcurrencyErr *ProviderConcurrencyError
		nonConcurrencyAttempts := 0
		totalAttempts := 0
		for levelIdx, level := range sortedLevels {
			providersInLevel := levelGroups[level]

			// 如果启用轮询，对同 Level 的 providers 进行轮询排序
			if roundRobinEnabled {
				providersInLevel = prs.roundRobinOrderGemini(level, providersInLevel)
			}

			fmt.Printf("[Gemini] === 尝试 Level %d（%d 个 provider）===\n", level, len(providersInLevel))

			for idx, provider := range providersInLevel {
				fmt.Printf("[Gemini]   [%d/%d] Provider: %s\n", idx+1, len(providersInLevel), provider.Name)

				totalAttempts++
				ok, err, responseWritten := attempt(&provider)
				if ok {
					_ = prs.blacklistService.RecordSuccess("gemini", provider.Name)
					// 记录最后使用的供应商
					prs.setLastUsedProvider("gemini", provider.Name)
					fmt.Printf("[Gemini] ✓ 请求完成 | Provider: %s\n", provider.Name)
					return // 成功，退出
				}

				if cerr, abort := isProviderConcurrencyAbort(err); abort {
					fmt.Printf("[Gemini][Concurrency] 🛑 Provider %s 排队超时 (%.2fs, 上限=%d)，按 wait 策略直接返回 429\n",
						provider.Name, cerr.Waited.Seconds(), cerr.Limit)
					writeProviderConcurrencyExceeded(c, ProviderKindGemini, cerr)
					return
				}
				if cerr, failover := isProviderConcurrencyFailover(err); failover {
					fmt.Printf("[Gemini][Concurrency] ⏭️ Provider %s 已达最大并发 (%d, 策略=%s)，跳过并切换其他渠道（不计失败）\n",
						provider.Name, cerr.Limit, cerr.Overflow)
					lastConcurrencyErr = cerr
					continue
				}

				// 客户端中断：不计入失败，也不再继续调度
				if errors.Is(err, errClientAbort) {
					fmt.Printf("[Gemini] 客户端中断，停止调度: %s\n", provider.Name)
					return
				}
				nonConcurrencyAttempts++

				// 【关键修复】如果响应已写入客户端，不能降级到其他 provider，直接返回
				if responseWritten {
					fmt.Printf("[Gemini] ⚠️ 响应已部分写入，无法降级: %s | 错误: %v\n", provider.Name, err)
					_ = prs.blacklistService.RecordFailure("gemini", provider.Name)
					return
				}

				// 失败，记录并继续（客户端请求错误不计入失败）
				lastErr = err
				lastProvider = provider.Name
				var statusErr *upstreamStatusError
				if !(errors.As(err, &statusErr) && statusErr.isClientRequestError()) {
					_ = prs.blacklistService.RecordFailure("gemini", provider.Name)
				}

				// 发送切换通知：同 Level 的下一个，或后续 Level 的第一个
				if prs.notificationService != nil {
					nextProvider := ""
					if idx+1 < len(providersInLevel) {
						nextProvider = providersInLevel[idx+1].Name
					} else {
						for _, nextLevel := range sortedLevels[levelIdx+1:] {
							if len(levelGroups[nextLevel]) > 0 {
								nextProvider = levelGroups[nextLevel][0].Name
								break
							}
						}
					}
					if nextProvider != "" {
						prs.notificationService.NotifyProviderSwitch(SwitchNotification{
							FromProvider: provider.Name,
							ToProvider:   nextProvider,
							Reason:       truncateErrorMessage(err.Error()),
							Platform:     ProviderKindGemini,
						})
					}
				}
			}

			fmt.Printf("[Gemini] Level %d 的所有 %d 个 provider 均失败，尝试下一 Level\n", level, len(providersInLevel))
		}

		if nonConcurrencyAttempts == 0 && lastConcurrencyErr != nil {
			writeProviderConcurrencyExceeded(c, ProviderKindGemini, lastConcurrencyErr)
			return
		}
		// 所有 Level 都失败
		fmt.Printf("[Gemini] ✗ 所有 provider 均失败 | 最后错误: %v\n", lastErr)
		writeGeminiFinalFailure(c, lastErr, lastProvider, totalAttempts)
	}
}

// geminiProvidersForRequest 加载 Gemini providers 并应用 relay key 的供应商白名单 / 专属绑定。
// 返回 false 时已写入错误响应。
func (prs *ProviderRelayService) geminiProvidersForRequest(c *gin.Context) ([]GeminiProvider, bool) {
	providers := prs.geminiService.GetProviders()
	if len(providers) == 0 {
		writeGeminiError(c, http.StatusNotFound, "no gemini providers configured")
		return nil, false
	}
	relayKey, err := prs.relayKeyForRequest(c)
	if err != nil {
		writeGeminiError(c, http.StatusUnauthorized, "relay key no longer exists")
		return nil, false
	}
	allowlist, restricted := geminiRelayKeyProviderAccess(relayKey)
	providers, skipped := filterGeminiProvidersByAllowlist(allowlist, restricted, providers)
	if restricted && len(providers) == 0 {
		writeGeminiError(c, http.StatusForbidden, "Relay key is not allowed to access any configured Gemini provider")
		return nil, false
	}
	if skipped > 0 {
		fmt.Printf("[Gemini] relay key provider 白名单已过滤 %d 个 provider\n", skipped)
	}
	return providers, true
}

func newGeminiRequestLog(c *gin.Context, isStream bool) *ReqeustLog {
	requestLog := &ReqeustLog{
		Platform:   ProviderKindGemini,
		IsStream:   isStream,
		ClientIP:   clientIPFromRequest(c.Request),
		RelayKeyID: relayKeyIDFromContext(c),
	}
	populateRequestLogIdentity(c, requestLog)
	return requestLog
}

// extractGeminiModelFromEndpoint 从 Gemini API endpoint 中提取模型名
// 例如 "/v1beta/models/gemini-2.5-pro:generateContent?alt=sse" -> "gemini-2.5-pro"
func extractGeminiModelFromEndpoint(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	// 移除查询参数
	if qIdx := strings.Index(endpoint, "?"); qIdx >= 0 {
		endpoint = endpoint[:qIdx]
	}
	// 查找 models/ 后面的部分
	idx := strings.Index(endpoint, "models/")
	if idx == -1 {
		return ""
	}
	rest := endpoint[idx+len("models/"):]
	if rest == "" {
		return ""
	}
	// 移除动作部分（如 :generateContent, :streamGenerateContent）
	if colonIdx := strings.Index(rest, ":"); colonIdx >= 0 {
		rest = rest[:colonIdx]
	}
	return strings.TrimSpace(rest)
}

// rewriteGeminiEndpointModel 把 endpoint 中 models/{model} 段替换为 newModel（保留动作和查询参数）
func rewriteGeminiEndpointModel(endpoint, newModel string) string {
	if newModel == "" {
		return endpoint
	}
	path, query := endpoint, ""
	if qIdx := strings.Index(endpoint, "?"); qIdx >= 0 {
		path, query = endpoint[:qIdx], endpoint[qIdx:]
	}
	idx := strings.Index(path, "models/")
	if idx == -1 {
		return endpoint
	}
	start := idx + len("models/")
	end := len(path)
	if colonIdx := strings.Index(path[start:], ":"); colonIdx >= 0 {
		end = start + colonIdx
	}
	return path[:start] + newModel + path[end:] + query
}

// geminiSkippedRequestHeaders 不转发给上游的请求头：认证头由 provider 注入；
// Accept-Encoding 交给 Transport 处理，确保响应被透明解压后才能解析用量和清洗 SSE。
var geminiSkippedRequestHeaders = map[string]struct{}{
	"authorization": {}, "x-goog-api-key": {}, "accept-encoding": {}, "content-length": {}, "host": {},
	"connection": {}, "keep-alive": {}, "proxy-connection": {}, "proxy-authorization": {},
	"te": {}, "trailer": {}, "transfer-encoding": {}, "upgrade": {},
}

// copyGeminiResponseHeaders 复制上游响应头，跳过 hop-by-hop 和长度/编码头（响应体可能被改写）
func copyGeminiResponseHeaders(dst, src http.Header) {
	for key, values := range src {
		switch strings.ToLower(key) {
		case "content-length", "content-encoding", "connection", "keep-alive", "proxy-authenticate",
			"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

// forwardGeminiRequest 转发 Gemini 请求到指定 provider
// 返回 (成功, 错误, 是否已写入响应)
// 【重要】当 responseWritten=true 时，调用方不得重试或降级，因为响应头/数据已发送给客户端
// 客户端中断时返回的错误包裹 errClientAbort，调用方不应计入 provider 失败。
func (prs *ProviderRelayService) forwardGeminiRequest(
	c *gin.Context,
	provider *GeminiProvider,
	method string,
	endpoint string,
	bodyBytes []byte,
	isStream bool,
	requestLog *ReqeustLog,
	requestStart time.Time,
) (success bool, err error, responseWritten bool) {
	providerStart := time.Now()
	requestCtx := c.Request.Context()

	// 模型映射：改写路径中的模型段
	requestedModel := extractGeminiModelFromEndpoint(endpoint)
	if requestedModel != "" {
		if effectiveModel := provider.GetEffectiveModel(requestedModel); effectiveModel != requestedModel {
			fmt.Printf("[Gemini] Provider %s 模型映射: %s -> %s\n", provider.Name, requestedModel, effectiveModel)
			endpoint = rewriteGeminiEndpointModel(endpoint, effectiveModel)
		}
	}

	// 构建目标 URL
	targetURL := strings.TrimSuffix(provider.BaseURL, "/") + endpoint

	// 预先填充日志，保证失败也能记录 provider 和模型
	requestLog.Provider = provider.Name
	// 【修复】每次尝试开始前重置 HttpCode，避免重试时沿用上一次的状态码
	requestLog.HttpCode = 0
	requestLog.ResponseModel = ""
	// 优先从 endpoint 提取模型名（如 gemini-2.5-pro），否则回退到 provider.Model
	if extractedModel := extractGeminiModelFromEndpoint(endpoint); extractedModel != "" {
		requestLog.Model = extractedModel
	} else {
		requestLog.Model = provider.Model
	}
	defaultActiveRequestTracker.Update(requestLog.ActiveRequestID, requestLog)

	if isClientAbortError(requestCtx, requestCtx.Err()) {
		requestLog.SkipLog = true
		return false, errClientAbort, false
	}

	// Adapt per provider so retries/failover retain the original client request.
	// Apply to both streaming and non-streaming Gemini tool calls.
	if provider.FixFunctionCallFragments {
		var adaptErr error
		bodyBytes, adaptErr = adaptGeminiToolSchemas(bodyBytes)
		if adaptErr != nil {
			setRequestLogError(requestLog, adaptErr.Error())
			return false, adaptErr, false
		}
	}

	// 创建 HTTP 请求：绑定客户端请求的 context，客户端断开时上游请求随之取消
	var body io.Reader
	if bodyBytes != nil {
		body = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(requestCtx, method, targetURL, body)
	if err != nil {
		setRequestLogError(requestLog, fmt.Sprintf("创建请求失败: %v", err))
		return false, fmt.Errorf("创建请求失败: %w", err), false
	}

	// 复制请求头，但剔除客户端认证头和 hop-by-hop 头，由 provider 配置统一注入上游认证
	for key, values := range c.Request.Header {
		if _, skip := geminiSkippedRequestHeaders[strings.ToLower(key)]; skip {
			continue
		}
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// 始终覆盖上游 API Key：provider 配置为空时也删除，防止客户端 key 透传
	if provider.APIKey != "" {
		req.Header.Set("x-goog-api-key", provider.APIKey)
	} else {
		req.Header.Del("x-goog-api-key")
	}

	// 发送请求：复用连接池，不设整体超时（长流式输出由客户端 context 控制生命周期）
	client := prs.httpClient
	if client == nil {
		client = newRelayHTTPClient()
	}
	resp, err := client.Do(req)
	providerDuration := time.Since(providerStart).Seconds()

	if err != nil {
		if isClientAbortError(requestCtx, err) {
			requestLog.SkipLog = true
			return false, fmt.Errorf("%w: %v", errClientAbort, err), false
		}
		fmt.Printf("[Gemini]   ✗ 失败: %s | 错误: %v | 耗时: %.2fs\n", provider.Name, err, providerDuration)
		setRequestLogError(requestLog, fmt.Sprintf("请求失败: %v", err))
		return false, fmt.Errorf("请求失败: %w", err), false
	}
	defer resp.Body.Close()

	// 先记录上游状态码，失败场景也能落库
	requestLog.HttpCode = resp.StatusCode

	// 检查响应状态
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errorBody, _ := io.ReadAll(io.LimitReader(resp.Body, codexErrorBodyMaxBytes))
		fmt.Printf("[Gemini]   ✗ 失败: %s | HTTP %d | 耗时: %.2fs\n", provider.Name, resp.StatusCode, providerDuration)
		setRequestLogError(requestLog, fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(errorBody)))
		return false, &upstreamStatusError{
			StatusCode:  resp.StatusCode,
			Body:        string(errorBody),
			ContentType: resp.Header.Get("Content-Type"),
		}, false
	}

	fmt.Printf("[Gemini]   ✓ 连接成功: %s | HTTP %d | 耗时: %.2fs\n", provider.Name, resp.StatusCode, providerDuration)

	// 处理响应
	if isStream {
		// 流式模式：先写 header 再流式传输
		copyGeminiResponseHeaders(c.Writer.Header(), resp.Header)
		c.Header("X-Accel-Buffering", "no")
		c.Status(resp.StatusCode)
		c.Writer.Flush()
		// 【重要】从 Flush() 开始，响应头已写入客户端，任何失败都不能重试
		var stitcher *geminiFunctionCallStitcher
		if provider.FixFunctionCallFragments {
			stitcher = &geminiFunctionCallStitcher{}
		}
		sanitize := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") ||
			strings.Contains(endpoint, "alt=sse")
		observation := &geminiStreamObservation{}
		copyErr := streamGeminiResponseWithHook(resp.Body, c.Writer, requestLog, requestStart, geminiStreamOptions{
			stitcher:    stitcher,
			sanitize:    sanitize,
			observation: observation,
		})
		if copyErr != nil {
			if isClientAbortError(requestCtx, copyErr) {
				fmt.Printf("[Gemini]   客户端中断流式传输: %s\n", provider.Name)
				requestLog.SkipLog = true
				return false, fmt.Errorf("%w: %v", errClientAbort, copyErr), true
			}
			fmt.Printf("[Gemini]   ⚠️ 流式传输中断: %s | 错误: %v\n", provider.Name, copyErr)
			// 上游流中断：已写入部分响应，客户端会收到不完整数据
			setRequestLogError(requestLog, "上游流中断: "+copyErr.Error())
			return false, fmt.Errorf("流式传输中断: %w", copyErr), true
		}
		if observation.errorMessage != "" {
			fmt.Printf("[Gemini]   ⚠️ 流内返回错误: %s | %s\n", provider.Name, observation.errorMessage)
			setRequestLogError(requestLog, "流内错误: "+observation.errorMessage)
			return false, fmt.Errorf("流内错误: %s", observation.errorMessage), true
		}
		if observation.truncated() {
			fmt.Printf("[Gemini]   ⚠️ SSE 流截断（%d 个候选事件，无 finishReason）: %s\n", observation.candidateEvents, provider.Name)
			setRequestLogError(requestLog, "SSE 流截断：无 finishReason")
			return false, errStreamTruncated, true
		}
	} else {
		// 非流式模式：先读完 body 再写 header（允许读取失败时重试）
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			if isClientAbortError(requestCtx, readErr) {
				requestLog.SkipLog = true
				return false, fmt.Errorf("%w: %v", errClientAbort, readErr), false
			}
			fmt.Printf("[Gemini]   ⚠️ 读取响应失败: %s | 错误: %v\n", provider.Name, readErr)
			setRequestLogError(requestLog, fmt.Sprintf("读取响应失败: %v", readErr))
			// 【修复】此时 header 尚未写入客户端，可以重试/降级
			return false, fmt.Errorf("读取响应失败: %w", readErr), false
		}
		// 解析 Gemini 用量数据
		parseGeminiUsageMetadata(body, requestLog)
		// 读取成功后再写 header 和 body
		copyGeminiResponseHeaders(c.Writer.Header(), resp.Header)
		c.Data(resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}

	return true, nil, true
}

// parseGeminiUsageMetadata 从 Gemini 非流式响应中提取用量，填充 request_log
// 复用 mergeGeminiUsageMetadata 统一解析逻辑
func parseGeminiUsageMetadata(body []byte, reqLog *ReqeustLog) {
	if len(body) == 0 || reqLog == nil {
		return
	}
	captureResponseModel(string(body), reqLog)
	usage := gjson.GetBytes(body, "usageMetadata")
	if !usage.Exists() {
		return
	}
	mergeGeminiUsageMetadata(usage, reqLog)
}

// geminiModelsHandler 处理 GET /gemini/{v1beta|v1}/models 模型列表请求
// 客户端（如 Antigravity CLI）启动探测 / 运维验证用；不需要 Level 分组降级和重试循环
func (prs *ProviderRelayService) geminiModelsHandler(apiVersion string) gin.HandlerFunc {
	return func(c *gin.Context) {
		fmt.Printf("[Gemini] 收到模型列表请求: %s/models\n", apiVersion)

		providers, ok := prs.geminiProvidersForRequest(c)
		if !ok {
			return
		}

		// 过滤可用的 providers（启用 + BaseURL 配置 + 未被拉黑）
		var activeProviders []GeminiProvider
		for _, p := range providers {
			if !p.Enabled || p.BaseURL == "" {
				continue
			}
			if isBlacklisted, _ := prs.blacklistService.IsBlacklisted("gemini", p.Name); isBlacklisted {
				continue
			}
			activeProviders = append(activeProviders, p)
		}
		if len(activeProviders) == 0 {
			writeGeminiError(c, http.StatusNotFound, "no active gemini provider (all disabled or blacklisted)")
			return
		}

		// 顺序尝试，首个成功即返回
		// 【重要】models 是探测端点，不参与黑名单状态机：
		// 多数上游代理只转发 generateContent、不实现 GET models（返回 404），
		// 计入失败会把推理正常的 provider 拉黑，影响主链路
		var lastErr error
		for i := range activeProviders {
			provider := activeProviders[i]
			requestLog := newGeminiRequestLog(c, false)
			requestLog.Model = "models"
			start := time.Now()
			activeRequestID := defaultActiveRequestTracker.Start(requestLog, start)
			requestLog.ActiveRequestID = activeRequestID
			ok, err, _ := prs.forwardGeminiRequest(c, &provider, http.MethodGet, apiVersion+"/models", nil, false, requestLog, start)
			defaultActiveRequestTracker.Finish(activeRequestID)
			writeAttemptLog(requestLog, start)
			if ok {
				return
			}
			if errors.Is(err, errClientAbort) {
				return
			}
			fmt.Printf("[Gemini] 模型列表失败: %s | 错误: %v\n", provider.Name, err)
			lastErr = err
		}

		writeGeminiError(c, http.StatusBadGateway, "all gemini providers failed: "+truncateErrorMessage(lastErr.Error()))
	}
}

// customCliProxyHandler 处理自定义 CLI 工具的 API 请求
// 路由格式: /custom/:toolId/v1/messages
// toolId 用于区分不同的 CLI 工具，对应 provider kind 为 "custom:{toolId}"
func (prs *ProviderRelayService) customCliProxyHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 从 URL 参数提取 toolId
		toolId := c.Param("toolId")
		if toolId == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "toolId is required"})
			return
		}

		// 构建 provider kind（格式: "custom:{toolId}"）
		kind := "custom:" + toolId
		endpoint := "/v1/messages"

		fmt.Printf("[CustomCLI] 收到请求: toolId=%s, kind=%s\n", toolId, kind)

		// 读取请求体
		var bodyBytes []byte
		var peakBodyBytes int
		if c.Request.Body != nil {
			data, err := readHTTPRequestBody(c.Request)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
				return
			}
			bodyBytes = data
			peakBodyBytes = len(bodyBytes)
			c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		}
		defer func() {
			bodyBytes = nil
			maybeReleaseLargePayloadMemory(peakBodyBytes)
		}()

		isStream := gjson.GetBytes(bodyBytes, "stream").Bool()
		requestedModel := gjson.GetBytes(bodyBytes, "model").String()
		c.Set(requestedModelContextKey, requestedModel)

		if requestedModel == "" {
			fmt.Printf("[CustomCLI][WARN] 请求未指定模型名，无法执行模型智能降级\n")
		}

		// 加载该 CLI 工具的 providers
		providers, err := prs.providerService.LoadProviders(kind)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("failed to load providers for %s: %v", kind, err)})
			return
		}

		// 过滤可用的 providers
		active := make([]Provider, 0, len(providers))
		skippedCount := 0
		for _, provider := range providers {
			if !provider.Enabled || provider.APIURL == "" || provider.APIKey == "" {
				continue
			}

			if errs := provider.ValidateConfiguration(); len(errs) > 0 {
				fmt.Printf("[CustomCLI][WARN] Provider %s 配置验证失败，已自动跳过: %v\n", provider.Name, errs)
				skippedCount++
				continue
			}

			if requestedModel != "" && !provider.IsModelSupported(requestedModel) {
				fmt.Printf("[CustomCLI][INFO] Provider %s 不支持模型 %s，已跳过\n", provider.Name, requestedModel)
				skippedCount++
				continue
			}

			// 黑名单检查
			if isBlacklisted, until := prs.blacklistService.IsBlacklisted(kind, provider.Name); isBlacklisted {
				fmt.Printf("[CustomCLI] ⛔ Provider %s 已拉黑，过期时间: %v\n", provider.Name, until.Format("15:04:05"))
				skippedCount++
				continue
			}

			active = append(active, provider)
		}

		if len(active) == 0 {
			if requestedModel != "" {
				c.JSON(http.StatusNotFound, gin.H{
					"error": fmt.Sprintf("没有可用的 provider 支持模型 '%s'（已跳过 %d 个不兼容的 provider）", requestedModel, skippedCount),
				})
			} else {
				c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("no providers available for %s", kind)})
			}
			return
		}

		fmt.Printf("[CustomCLI][INFO] 找到 %d 个可用的 provider（已过滤 %d 个）：", len(active), skippedCount)
		for _, p := range active {
			fmt.Printf("%s ", p.Name)
		}
		fmt.Println()

		// 按 Level 分组
		levelGroups := make(map[int][]Provider)
		for _, provider := range active {
			level := provider.Level
			if level <= 0 {
				level = 1
			}
			levelGroups[level] = append(levelGroups[level], provider)
		}

		levels := make([]int, 0, len(levelGroups))
		for level := range levelGroups {
			levels = append(levels, level)
		}
		sort.Ints(levels)

		fmt.Printf("[CustomCLI][INFO] 共 %d 个 Level 分组：%v\n", len(levels), levels)

		query := flattenQuery(c.Request.URL.Query())
		clientHeaders := cloneHeaders(c.Request.Header)

		// 获取拉黑功能开关状态
		blacklistEnabled := prs.blacklistService.ShouldUseFixedMode()

		// 【拉黑模式】：同 Provider 重试直到被拉黑，然后切换到下一个 Provider
		if blacklistEnabled {
			// 缓存轮询设置（单次请求级别，避免重复读取配置文件）
			roundRobinSettingEnabled := prs.isRoundRobinSettingEnabled()
			if roundRobinSettingEnabled {
				fmt.Printf("[CustomCLI][INFO] 🔒 拉黑模式 + 轮询负载均衡\n")
			} else {
				fmt.Printf("[CustomCLI][INFO] 🔒 拉黑模式（顺序调度）\n")
			}

			// 获取重试配置
			retryConfig := prs.blacklistService.GetRetryConfig()
			maxRetryPerProvider := retryConfig.FailureThreshold
			retryWaitSeconds := retryConfig.RetryWaitSeconds
			fmt.Printf("[CustomCLI][INFO] 重试配置: 每 Provider 最多 %d 次重试，间隔 %d 秒\n",
				maxRetryPerProvider, retryWaitSeconds)

			var lastError error
			var lastProvider string
			var lastConcurrencyErr *ProviderConcurrencyError
			nonConcurrencyAttempts := 0
			totalAttempts := 0

			// 遍历所有 Level 和 Provider
			for _, level := range levels {
				providersInLevel := levelGroups[level]

				// 如果启用轮询，对同 Level 的 providers 进行轮询排序
				if roundRobinSettingEnabled {
					providersInLevel = prs.roundRobinOrder(kind, level, providersInLevel)
				}

				fmt.Printf("[CustomCLI][INFO] === 尝试 Level %d（%d 个 provider）===\n", level, len(providersInLevel))

				for _, provider := range providersInLevel {
					// 检查是否已被拉黑（跳过已拉黑的 provider）
					if blacklisted, until := prs.blacklistService.IsBlacklisted(kind, provider.Name); blacklisted {
						fmt.Printf("[CustomCLI][INFO] ⏭️ 跳过已拉黑的 Provider: %s (解禁时间: %v)\n", provider.Name, until)
						continue
					}

					// 获取实际模型名
					effectiveModel := provider.GetEffectiveModel(requestedModel)
					currentBodyBytes := bodyBytes
					if effectiveModel != requestedModel && requestedModel != "" {
						fmt.Printf("[CustomCLI][INFO] Provider %s 映射模型: %s -> %s\n", provider.Name, requestedModel, effectiveModel)
						modifiedBody, err := ReplaceModelInRequestBody(bodyBytes, effectiveModel)
						if err != nil {
							fmt.Printf("[CustomCLI][ERROR] 模型映射失败: %v，跳过此 Provider\n", err)
							continue
						}
						currentBodyBytes = modifiedBody
					}

					// 获取有效端点
					effectiveEndpoint := provider.GetEffectiveEndpoint(endpoint)

					// 同 Provider 内重试循环
					for retryCount := 0; retryCount < maxRetryPerProvider; retryCount++ {
						totalAttempts++

						// 再次检查是否已被拉黑（重试过程中可能被拉黑）
						if blacklisted, _ := prs.blacklistService.IsBlacklisted(kind, provider.Name); blacklisted {
							fmt.Printf("[CustomCLI][INFO] 🚫 Provider %s 已被拉黑，切换到下一个\n", provider.Name)
							break
						}

						fmt.Printf("[CustomCLI][INFO] [拉黑模式] Provider: %s (Level %d) | 重试 %d/%d | Model: %s\n",
							provider.Name, level, retryCount+1, maxRetryPerProvider, effectiveModel)

						startTime := time.Now()
						ok, err := prs.forwardRequestWithConcurrency(c, kind, provider, effectiveEndpoint, query, clientHeaders, currentBodyBytes, isStream, effectiveModel)
						duration := time.Since(startTime)

						if ok {
							fmt.Printf("[CustomCLI][INFO] ✓ 成功: %s | 重试 %d 次 | 耗时: %.2fs\n",
								provider.Name, retryCount+1, duration.Seconds())
							if err := prs.blacklistService.RecordSuccess(kind, provider.Name); err != nil {
								fmt.Printf("[CustomCLI][WARN] 清零失败计数失败: %v\n", err)
							}
							prs.setLastUsedProvider(kind, provider.Name)
							return
						}

						if cerr, abort := isProviderConcurrencyAbort(err); abort {
							fmt.Printf("[CustomCLI][Concurrency] 🛑 Provider %s 排队超时 (%.2fs, 上限=%d)，按 wait 策略直接返回 429\n",
								provider.Name, cerr.Waited.Seconds(), cerr.Limit)
							writeProviderConcurrencyExceeded(c, kind, cerr)
							return
						}
						if cerr, failover := isProviderConcurrencyFailover(err); failover {
							fmt.Printf("[CustomCLI][Concurrency] ⏭️ Provider %s 已达最大并发 (%d, 策略=%s)，跳过并切换其他渠道（不计失败）\n",
								provider.Name, cerr.Limit, cerr.Overflow)
							lastConcurrencyErr = cerr
							break
						}

						nonConcurrencyAttempts++
						// 失败处理
						lastError = err
						lastProvider = provider.Name

						errorMsg := "未知错误"
						if err != nil {
							errorMsg = err.Error()
						}
						fmt.Printf("[CustomCLI][WARN] ✗ 失败: %s | 重试 %d/%d | 错误: %s | 耗时: %.2fs\n",
							provider.Name, retryCount+1, maxRetryPerProvider, errorMsg, duration.Seconds())

						// 客户端中断不计入失败次数，直接返回
						if errors.Is(err, errClientAbort) {
							fmt.Printf("[CustomCLI][INFO] 客户端中断，停止重试\n")
							return
						}

						// 记录失败次数（可能触发拉黑）
						if err := prs.blacklistService.RecordFailure(kind, provider.Name); err != nil {
							fmt.Printf("[CustomCLI][ERROR] 记录失败到黑名单失败: %v\n", err)
						}

						// 检查是否刚被拉黑
						if blacklisted, _ := prs.blacklistService.IsBlacklisted(kind, provider.Name); blacklisted {
							fmt.Printf("[CustomCLI][INFO] 🚫 Provider %s 达到失败阈值，已被拉黑，切换到下一个\n", provider.Name)
							break
						}

						// 等待后重试（除非是最后一次）
						if retryCount < maxRetryPerProvider-1 {
							fmt.Printf("[CustomCLI][INFO] ⏳ 等待 %d 秒后重试...\n", retryWaitSeconds)
							// 客户端已断开时不再等待和重试
							select {
							case <-c.Request.Context().Done():
								return
							case <-time.After(time.Duration(retryWaitSeconds) * time.Second):
							}
						}
					}
				}
			}

			if nonConcurrencyAttempts == 0 && lastConcurrencyErr != nil {
				writeProviderConcurrencyExceeded(c, kind, lastConcurrencyErr)
				return
			}
			// 所有 Provider 都失败或被拉黑
			fmt.Printf("[CustomCLI][ERROR] 💥 拉黑模式：所有 Provider 都失败或被拉黑（共尝试 %d 次）\n", totalAttempts)

			errorMsg := "未知错误"
			if lastError != nil {
				errorMsg = lastError.Error()
			}
			c.JSON(http.StatusBadGateway, gin.H{
				"error":         fmt.Sprintf("所有 Provider 都失败或被拉黑，最后尝试: %s - %s", lastProvider, errorMsg),
				"lastProvider":  lastProvider,
				"totalAttempts": totalAttempts,
				"mode":          "blacklist_retry",
				"hint":          "拉黑模式已开启，同 Provider 重试到拉黑再切换。如需立即降级请关闭拉黑功能",
			})
			return
		}

		// 【降级模式】：失败自动尝试下一个 provider
		roundRobinEnabled := prs.isRoundRobinEnabled()
		if roundRobinEnabled {
			fmt.Printf("[CustomCLI][INFO] 🔄 降级模式 + 轮询负载均衡\n")
		} else {
			fmt.Printf("[CustomCLI][INFO] 🔄 降级模式（顺序降级）\n")
		}

		var lastError error
		var lastProvider string
		var lastDuration time.Duration
		var lastConcurrencyErr *ProviderConcurrencyError
		nonConcurrencyAttempts := 0
		totalAttempts := 0

		for _, level := range levels {
			providersInLevel := levelGroups[level]

			// 如果启用轮询，对同 Level 的 providers 进行轮询排序
			if roundRobinEnabled {
				providersInLevel = prs.roundRobinOrder(kind, level, providersInLevel)
			}

			fmt.Printf("[CustomCLI][INFO] === 尝试 Level %d（%d 个 provider）===\n", level, len(providersInLevel))

			for i, provider := range providersInLevel {
				totalAttempts++

				effectiveModel := provider.GetEffectiveModel(requestedModel)
				currentBodyBytes := bodyBytes
				if effectiveModel != requestedModel && requestedModel != "" {
					fmt.Printf("[CustomCLI][INFO] Provider %s 映射模型: %s -> %s\n", provider.Name, requestedModel, effectiveModel)
					modifiedBody, err := ReplaceModelInRequestBody(bodyBytes, effectiveModel)
					if err != nil {
						fmt.Printf("[CustomCLI][ERROR] 替换模型名失败: %v\n", err)
						continue
					}
					currentBodyBytes = modifiedBody
				}

				fmt.Printf("[CustomCLI][INFO]   [%d/%d] Provider: %s | Model: %s\n", i+1, len(providersInLevel), provider.Name, effectiveModel)
				// 获取有效的端点（用户配置优先）
				effectiveEndpoint := provider.GetEffectiveEndpoint(endpoint)

				startTime := time.Now()
				ok, err := prs.forwardRequestWithConcurrency(c, kind, provider, effectiveEndpoint, query, clientHeaders, currentBodyBytes, isStream, effectiveModel)
				duration := time.Since(startTime)

				if ok {
					fmt.Printf("[CustomCLI][INFO]   ✓ Level %d 成功: %s | 耗时: %.2fs\n", level, provider.Name, duration.Seconds())
					if err := prs.blacklistService.RecordSuccess(kind, provider.Name); err != nil {
						fmt.Printf("[CustomCLI][WARN] 清零失败计数失败: %v\n", err)
					}
					prs.setLastUsedProvider(kind, provider.Name)
					return
				}

				if cerr, abort := isProviderConcurrencyAbort(err); abort {
					fmt.Printf("[CustomCLI][Concurrency] 🛑 Provider %s 排队超时 (%.2fs, 上限=%d)，按 wait 策略直接返回 429\n",
						provider.Name, cerr.Waited.Seconds(), cerr.Limit)
					writeProviderConcurrencyExceeded(c, kind, cerr)
					return
				}
				if cerr, failover := isProviderConcurrencyFailover(err); failover {
					fmt.Printf("[CustomCLI][Concurrency] ⏭️ Provider %s 已达最大并发 (%d, 策略=%s)，跳过并切换其他渠道（不计失败）\n",
						provider.Name, cerr.Limit, cerr.Overflow)
					lastConcurrencyErr = cerr
					continue
				}

				nonConcurrencyAttempts++
				lastError = err
				lastProvider = provider.Name
				lastDuration = duration

				errorMsg := "未知错误"
				if err != nil {
					errorMsg = err.Error()
				}
				fmt.Printf("[CustomCLI][WARN]   ✗ Level %d 失败: %s | 错误: %s | 耗时: %.2fs\n",
					level, provider.Name, errorMsg, duration.Seconds())

				if errors.Is(err, errClientAbort) {
					fmt.Printf("[CustomCLI][INFO] 客户端中断，停止后续降级: %s\n", provider.Name)
					return
				} else if err := prs.blacklistService.RecordFailure(kind, provider.Name); err != nil {
					fmt.Printf("[CustomCLI][ERROR] 记录失败到黑名单失败: %v\n", err)
				}

				// 发送切换通知
				if prs.notificationService != nil {
					nextProvider := ""
					if i+1 < len(providersInLevel) {
						nextProvider = providersInLevel[i+1].Name
					} else {
						for _, nextLevel := range levels {
							if nextLevel > level && len(levelGroups[nextLevel]) > 0 {
								nextProvider = levelGroups[nextLevel][0].Name
								break
							}
						}
					}
					if nextProvider != "" {
						prs.notificationService.NotifyProviderSwitch(SwitchNotification{
							FromProvider: provider.Name,
							ToProvider:   nextProvider,
							Reason:       errorMsg,
							Platform:     kind,
						})
					}
				}
			}

			fmt.Printf("[CustomCLI][WARN] Level %d 的所有 %d 个 provider 均失败，尝试下一 Level\n", level, len(providersInLevel))
		}

		if nonConcurrencyAttempts == 0 && lastConcurrencyErr != nil {
			writeProviderConcurrencyExceeded(c, kind, lastConcurrencyErr)
			return
		}
		// 所有 provider 都失败
		errorMsg := "未知错误"
		if lastError != nil {
			errorMsg = lastError.Error()
		}
		fmt.Printf("[CustomCLI][ERROR] 所有 %d 个 provider 均失败，最后尝试: %s | 错误: %s\n",
			totalAttempts, lastProvider, errorMsg)

		c.JSON(http.StatusBadGateway, gin.H{
			"error":          fmt.Sprintf("所有 %d 个 provider 均失败，最后错误: %s", totalAttempts, errorMsg),
			"last_provider":  lastProvider,
			"last_duration":  fmt.Sprintf("%.2fs", lastDuration.Seconds()),
			"total_attempts": totalAttempts,
		})
	}
}

// forwardModelsRequest 共享的 /v1/models 请求转发逻辑
// 返回 (selectedProvider, error)
func (prs *ProviderRelayService) forwardModelsRequest(
	c *gin.Context,
	kind string,
	logPrefix string,
) error {
	fmt.Printf("[%s] 收到 /v1/models 请求, kind=%s\n", logPrefix, kind)

	// 加载 providers
	providers, err := prs.providerService.LoadProviders(kind)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load providers"})
		return fmt.Errorf("failed to load providers: %w", err)
	}
	relayKey, keyErr := prs.relayKeyForRequest(c)
	if keyErr != nil {
		writeOpenAIQuotaServiceError(c, http.StatusUnauthorized, "relay_key_not_found", "relay key no longer exists")
		return fmt.Errorf("relay key lookup failed: %w", keyErr)
	}
	allowlist, restricted := relayKeyProviderAccess(relayKey, kind)
	providers, _ = filterProvidersByAllowlist(allowlist, restricted, providers)
	if restricted && len(providers) == 0 {
		// 生图专属 Key：只返回其可访问的图片模型
		if relayKey != nil && relayKey.ProviderBinding != nil && relayKey.ProviderBinding.Kind == ProviderKindGPTImage &&
			prs.writeConfiguredImageModelsResponse(c, kind) {
			return nil
		}
		writeOpenAIProviderAccessDenied(c)
		return fmt.Errorf("relay key is not allowed to access %s providers", kind)
	}

	// 过滤可用的 providers（启用 + URL + APIKey）
	var activeProviders []Provider
	for _, provider := range providers {
		if !provider.Enabled || provider.APIURL == "" || provider.APIKey == "" {
			continue
		}

		// 黑名单检查：跳过已拉黑的 provider
		if isBlacklisted, until := prs.blacklistService.IsBlacklisted(kind, provider.Name); isBlacklisted {
			fmt.Printf("[%s] ⛔ Provider %s 已拉黑，过期时间: %v\n", logPrefix, provider.Name, until.Format("15:04:05"))
			continue
		}

		activeProviders = append(activeProviders, provider)
	}

	if len(activeProviders) == 0 {
		if prs.writeConfiguredImageModelsResponse(c, kind) {
			return nil
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "no providers available"})
		return fmt.Errorf("no providers available")
	}

	// 按 Level 分组并排序
	levelGroups := make(map[int][]Provider)
	for _, provider := range activeProviders {
		level := provider.Level
		if level <= 0 {
			level = 1
		}
		levelGroups[level] = append(levelGroups[level], provider)
	}

	levels := make([]int, 0, len(levelGroups))
	for level := range levelGroups {
		levels = append(levels, level)
	}
	sort.Ints(levels)

	// 尝试第一个可用的 provider（按 Level 升序）
	var selectedProvider *Provider
	for _, level := range levels {
		if len(levelGroups[level]) > 0 {
			p := levelGroups[level][0]
			selectedProvider = &p
			break
		}
	}

	if selectedProvider == nil {
		if prs.writeConfiguredImageModelsResponse(c, kind) {
			return nil
		}
		c.JSON(http.StatusNotFound, gin.H{"error": "no providers available"})
		return fmt.Errorf("no providers available after filtering")
	}

	fmt.Printf("[%s] 使用 Provider: %s | URL: %s\n", logPrefix, selectedProvider.Name, selectedProvider.APIURL)

	// 构建目标 URL（拼接 provider 的 APIURL 和 /v1/models）
	targetURL := joinURL(selectedProvider.APIURL, "/v1/models")

	// 创建 HTTP 请求
	req, err := http.NewRequest("GET", targetURL, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("创建请求失败: %v", err)})
		return fmt.Errorf("failed to create request: %w", err)
	}

	// 复制客户端请求头
	for key, values := range c.Request.Header {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// 根据认证方式设置请求头（默认 Bearer，与 v2.2.x 保持一致）
	authType := strings.ToLower(strings.TrimSpace(selectedProvider.ConnectivityAuthType))
	switch authType {
	case "x-api-key":
		req.Header.Set("x-api-key", selectedProvider.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	case "", "bearer":
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", selectedProvider.APIKey))
	default:
		headerName := strings.TrimSpace(selectedProvider.ConnectivityAuthType)
		if headerName == "" || strings.EqualFold(headerName, "custom") {
			headerName = "Authorization"
		}
		req.Header.Set(headerName, selectedProvider.APIKey)
	}

	// 设置默认 Accept 头
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}

	// 发送请求
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Printf("[%s] ✗ 请求失败: %s | 错误: %v\n", logPrefix, selectedProvider.Name, err)
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("请求失败: %v", err)})
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	// 读取响应
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		fmt.Printf("[%s] ✗ 读取响应失败: %s | 错误: %v\n", logPrefix, selectedProvider.Name, err)
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("读取响应失败: %v", err)})
		return fmt.Errorf("failed to read response: %w", err)
	}
	body = prs.appendConfiguredImageModelsToModelList(body, kind, relayKey)

	// 复制响应头
	for key, values := range resp.Header {
		for _, value := range values {
			c.Header(key, value)
		}
	}

	fmt.Printf("[%s] ✓ 成功: %s | HTTP %d\n", logPrefix, selectedProvider.Name, resp.StatusCode)

	// 返回响应
	c.Data(resp.StatusCode, resp.Header.Get("Content-Type"), body)
	return nil
}

// modelsHandler 处理 /v1/models 请求（OpenAI-compatible API）
// 将请求转发到第一个可用的 provider 并注入 API Key
func (prs *ProviderRelayService) modelsHandler(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		_ = prs.forwardModelsRequest(c, kind, "Models")
	}
}

// customModelsHandler 处理自定义 CLI 工具的 /v1/models 请求
// 路由格式: /custom/:toolId/v1/models
func (prs *ProviderRelayService) customModelsHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 从 URL 参数提取 toolId
		toolId := c.Param("toolId")
		if toolId == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "toolId is required"})
			return
		}

		// 构建 provider kind（格式: "custom:{toolId}"）
		kind := "custom:" + toolId

		_ = prs.forwardModelsRequest(c, kind, "CustomModels")
	}
}

// estimateInputTokens 在本地估算 Anthropic Messages 请求的输入 token 数。
// 用于上游不支持 /v1/messages/count_tokens 的场景。
// 中文按每字 1 token，英文按每 4 字符 1 token。
// 实现为 gjson 流式扫描（不建 interface{} 树），与 encoding/json 全量
// Unmarshal 版本语义等价：畸形 JSON / messages 非数组 → 返回 100。
func estimateInputTokens(bodyBytes []byte) int {
	if !gjson.ValidBytes(bodyBytes) {
		return 100
	}
	root := gjson.ParseBytes(bodyBytes)

	// 对齐旧版：messages 字段存在但非数组时 Unmarshal 报 UnmarshalTypeError → 100
	messages := root.Get("messages")
	if messages.Exists() && !messages.IsArray() {
		return 100
	}

	var totalChars int
	var cjkCount int

	systemText := extractTextGJSON(root.Get("system"))
	for _, ch := range systemText {
		if ch >= 0x4e00 && ch <= 0x9fff {
			cjkCount++
		}
		totalChars += len(string(ch))
	}

	messages.ForEach(func(_, message gjson.Result) bool {
		if !message.IsObject() {
			return true
		}
		// role 与旧版 fmt.Sprint(m["role"]) 对齐：缺失/显式 null → "<nil>"，
		// 非字符串 role 经 Value() 还原后 Sprint。
		txt := fmt.Sprint(message.Get("role").Value()) + "\n" + extractTextGJSON(message.Get("content"))
		for _, ch := range txt {
			if ch >= 0x4e00 && ch <= 0x9fff {
				cjkCount++
			}
			totalChars += len(string(ch))
		}
		return true
	})

	if tools := root.Get("tools"); tools.Exists() {
		totalChars += len(tools.Raw)
	}

	otherCount := totalChars - cjkCount
	if otherCount < 0 {
		otherCount = 0
	}
	estimated := cjkCount + (otherCount / 4) + 20
	if estimated < 1 {
		estimated = 1
	}
	return estimated
}

// extractTextGJSON 是旧版 extractText（interface{} 树）的 gjson 等价实现：
// 字符串原样返回；数组取 string 元素与 type=="text" 块的 text 字段（值经
// Value() 还原后 fmt.Sprint，与旧版 fmt.Sprint(m["text"]) 一致）以 \n 连接；
// 其他类型中，缺失字段与 JSON null（旧版 v==nil → ""）返回空串，数字/布尔
// 等标量经 fmt.Sprint(Value()) 格式化，与旧版 fmt.Sprint(v) 一致。
func extractTextGJSON(result gjson.Result) string {
	switch {
	case result.Type == gjson.String:
		return result.Str
	case result.IsArray():
		var parts []string
		result.ForEach(func(_, item gjson.Result) bool {
			if item.Type == gjson.String {
				parts = append(parts, item.Str)
			} else if item.IsObject() {
				if t, ok := gjsonStringField(item, "type"); ok && t == "text" {
					parts = append(parts, fmt.Sprint(item.Get("text").Value()))
				}
			}
			return true
		})
		return strings.Join(parts, "\n")
	default:
		// 旧版 extractText 开头有 v==nil 分支：字段缺失（树中无键 → nil）和
		// JSON null（解出 nil interface）都返回 ""。gjson 中两者 Type 均为
		// Null、Value() 均为 nil，需要在此归一到 ""；数字/布尔等标量才走
		// fmt.Sprint(Value())（与旧版 default 分支 fmt.Sprint(v) 一致）。
		if result.Type == gjson.Null {
			return ""
		}
		return fmt.Sprint(result.Value())
	}
}

// shouldDetectCodexDegradation 判断是否对当前 codex 请求启用降智检测重发。
// 仅对 /responses 入口（排除 count_tokens）且设置开启、特征值集合/次数有效时启用。
func shouldDetectCodexDegradation(as *AppSettingsService, kind, endpoint string) bool {
	if as == nil || kind != ProviderKindCodex {
		return false
	}
	if !isResponsesEndpoint(endpoint) || strings.HasSuffix(endpoint, "/count_tokens") {
		return false
	}
	settings, err := as.GetAppSettings()
	if err != nil {
		return false
	}
	if !settings.CodexDegradationResendEnabled {
		return false
	}
	if settings.CodexDegradationMaxResend <= 0 || len(settings.CodexDegradationReasoningTokens) == 0 {
		return false
	}
	return true
}

// isCodexDegradedReasoning 判断 reasoning_tokens 是否命中降智特征值集合（精确等于其中任一值）。
func isCodexDegradedReasoning(reasoning int, tokens []int) bool {
	for _, t := range tokens {
		if reasoning == t {
			return true
		}
	}
	return false
}

// forwardCodexWithDegradationRetry 对 codex 请求做降智检测：每次尝试都把上游响应完整缓冲到内存
// （不边收边发），解析 reasoning_tokens；命中特征值集合中任一值则丢弃并同 provider 重发，最多 maxResend 次；
// 非降智或最后一次（仍降智）把缓冲真实返回给客户端。每次尝试各写一条 request_log。
// 降智视为模型行为，不触发 RecordFailure/拉黑；真实上游错误/客户端中断则 return false 交回外层调度。
func (prs *ProviderRelayService) forwardCodexWithDegradationRetry(
	c *gin.Context,
	provider Provider,
	endpoint string,
	query map[string]string,
	headers map[string]string,
	bodyBytes []byte,
	isStream bool,
	model string,
	rewriteNamespaceResponse ...bool,
) (bool, error) {
	settings, err := prs.appSettings.GetAppSettings()
	if err != nil {
		return false, err
	}
	maxResend := settings.CodexDegradationMaxResend
	if maxResend < 0 {
		maxResend = 0
	}
	tokens := settings.CodexDegradationReasoningTokens

	targetURL := joinURL(provider.APIURL, endpoint)
	clientCtx := c.Request.Context()
	clientIP := clientIPFromRequest(c.Request)
	shouldRewriteNamespaceResponse := len(rewriteNamespaceResponse) > 0 && rewriteNamespaceResponse[0]
	bodyBytes, headers, historyAttempt := prs.prepareCodexHistoryAttempt(c, provider.Name, headers, bodyBytes)
	if historyAttempt != nil {
		historyAttempt.inspectEmpty = historyAttempt.unknownOwner ||
			(historyAttempt.sessionRequest == nil && shouldRewriteNamespaceResponse)
	}

	var activeID int64
	activeStarted := false
	keyID := relayKeyIDFromContext(c)
	requestCtx := clientCtx
	if prs.relayQuota != nil && keyID != "" {
		requestCtx = withCodexQuotaAttemptTracker(clientCtx, &codexQuotaAttemptTracker{
			service: prs, keyID: keyID, provider: provider.Name, model: model,
		})
	}
	defer func() {
		if activeStarted {
			defaultActiveRequestTracker.Finish(activeID)
		}
	}()
	finalize := func(log *ReqeustLog, attemptStart time.Time) {
		writeAttemptLog(log, attemptStart)
		if activeStarted {
			defaultActiveRequestTracker.Update(activeID, log)
		}
	}

	for attempt := 0; attempt <= maxResend; attempt++ {
		isLast := attempt == maxResend
		attemptStart := time.Now()
		attemptLog := &ReqeustLog{
			Platform:    ProviderKindCodex,
			Provider:    provider.Name,
			Model:       model,
			IsStream:    isStream,
			RelayKeyID:  keyID,
			ClientIP:    clientIP,
			ResendCount: attempt,
		}
		populateRequestLogIdentity(c, attemptLog)
		attemptLog.attachCodexTrace(codexTraceFromContext(clientCtx))
		if attempt == 0 {
			activeID = defaultActiveRequestTracker.Start(attemptLog, attemptStart)
			attemptLog.ActiveRequestID = activeID
			activeStarted = true
		}

		if isClientAbortError(clientCtx, clientCtx.Err()) {
			attemptLog.SkipLog = true
			finalize(attemptLog, attemptStart)
			return false, errClientAbort
		}

		var resp *xrequest.Response
		var postErr error
		resp, postErr = prs.postCodexResponsesRequestWithCapacityPreflight(
			requestCtx,
			targetURL,
			query,
			headers,
			bodyBytes,
			isStream,
			provider.Name,
			model,
			historyAttempt,
		)
		if resp != nil {
			attemptLog.HttpCode = resp.StatusCode()
		} else if recordCodexPreflightFailure(attemptLog, postErr) {
			finalize(attemptLog, attemptStart)
			return false, postErr
		}

		// 发送阶段错误
		if postErr != nil {
			if isClientAbortError(clientCtx, postErr) {
				attemptLog.SkipLog = true
				finalize(attemptLog, attemptStart)
				return false, fmt.Errorf("%w: %v", errClientAbort, postErr)
			}
			if resp != nil {
				if upstreamBody := extractUpstreamError(resp); upstreamBody != "" {
					setRequestLogError(attemptLog, upstreamBody)
					CodexParseTokenUsageFromResponse(resp.String(), attemptLog)
					finalize(attemptLog, attemptStart)
					return false, &upstreamHTTPStatusError{status: resp.StatusCode(), message: upstreamBody}
				}
			}
			setRequestLogError(attemptLog, postErr.Error())
			finalize(attemptLog, attemptStart)
			if attemptLog.HttpCode == http.StatusTooManyRequests {
				return false, &upstreamHTTPStatusError{status: attemptLog.HttpCode, message: postErr.Error()}
			}
			return false, postErr
		}
		if resp == nil {
			setRequestLogError(attemptLog, "empty response")
			finalize(attemptLog, attemptStart)
			return false, fmt.Errorf("empty response")
		}

		status := attemptLog.HttpCode
		if respErr := resp.Error(); respErr != nil {
			if isClientAbortError(clientCtx, respErr) || status == 0 {
				attemptLog.SkipLog = true
				finalize(attemptLog, attemptStart)
				return false, fmt.Errorf("%w: %v", errClientAbort, respErr)
			}
			errMsg := strings.TrimSpace(respErr.Error())
			if errMsg == "" {
				if upstreamBody := extractUpstreamError(resp); upstreamBody != "" {
					errMsg = upstreamBody
				}
			}
			setRequestLogError(attemptLog, errMsg)
			CodexParseTokenUsageFromResponse(resp.String(), attemptLog)
			finalize(attemptLog, attemptStart)
			if errMsg != "" {
				return false, &upstreamHTTPStatusError{status: status, message: errMsg}
			}
			return false, &upstreamHTTPStatusError{status: status}
		}

		// 非 2xx：上游失败，交回外层调度（不在此拉黑）
		if status != 0 && (status < http.StatusOK || status >= http.StatusMultipleChoices) {
			if upstreamBody := extractUpstreamError(resp); upstreamBody != "" {
				setRequestLogError(attemptLog, upstreamBody)
				CodexParseTokenUsageFromResponse(resp.String(), attemptLog)
				finalize(attemptLog, attemptStart)
				return false, &upstreamHTTPStatusError{status: status, message: upstreamBody}
			}
			setRequestLogError(attemptLog, fmt.Sprintf("upstream status %d", status))
			finalize(attemptLog, attemptStart)
			return false, &upstreamHTTPStatusError{status: status}
		}

		// 2xx / status==0：缓冲响应（不碰 c.Writer），解析 usage
		var (
			capturedStatus int
			capturedHeader http.Header
			capturedBody   []byte
			captureErr     error
		)
		streamResponse := isStreamResponse(resp, isStream)
		if shouldRewriteNamespaceResponse && !codexResponsePreflightFailedOpen(resp) && detectAndNormalizeJSONResponse(resp, isStream) {
			streamResponse = false
		}
		responseModified := 0
		responseObservation := codexResponseObservation{}
		responseDiagnostics := codexStreamDiagnostics{}
		if streamResponse {
			captureHooks := []xrequest.ResponseHook{responseObservation.Hook()}
			if shouldRewriteNamespaceResponse {
				captureHooks = append(captureHooks, responseDiagnostics.Hook())
				captureHooks = append(captureHooks, NewCodexMultiAgentNamespaceSSEHook(&responseModified))
			}
			capturedStatus, capturedHeader, capturedBody, captureErr = captureCodexStreamingResponse(resp, attemptLog, attemptStart, clientCtx, codexDegradationMaxBufferBytes, captureHooks...)
		} else {
			capturedStatus, capturedHeader, capturedBody, captureErr = captureCodexNonStreamingResponse(resp, attemptLog)
			responseObservation.observePayload(capturedBody)
			if shouldRewriteNamespaceResponse {
				responseDiagnostics.observePayload(capturedBody)
			}
		}
		if shouldRewriteNamespaceResponse {
			responseDiagnostics.LogZeroUsage(provider.Name, attemptLog)
		}

		if captureErr != nil {
			// 超限：已缓冲内容直接返回，不重发，视为成功
			if errors.Is(captureErr, errResponseTooLargeToBuffer) && len(capturedBody) > 0 {
				fmt.Printf("[Codex降智] Provider %s 响应超过缓冲上限 %d 字节，跳过检测直接返回已缓冲内容\n", provider.Name, codexDegradationMaxBufferBytes)
				if responseModified > 0 {
					fmt.Printf("[Codex Multi-Agent Namespace] Provider=%s direction=agents->collaboration modified=%d\n", provider.Name, responseModified)
				}
				if writeErr := writeCapturedResponse(c.Writer, capturedStatus, capturedHeader, capturedBody); writeErr != nil && isClientAbortError(clientCtx, writeErr) {
					attemptLog.SkipLog = true
				} else {
					responseObservation.onSuccess = func() {
						prs.commitCodexSessionAttempt(historyAttempt, &responseObservation)
					}
					responseObservation.commitIfSuccessful()
				}
				finalize(attemptLog, attemptStart)
				return true, nil
			}
			if isClientAbortError(clientCtx, captureErr) || errors.Is(captureErr, errClientAbort) {
				attemptLog.SkipLog = true
			}
			finalize(attemptLog, attemptStart)
			if errors.Is(captureErr, errClientAbort) {
				return false, captureErr
			}
			return false, fmt.Errorf("%w: %v", errClientAbort, captureErr)
		}

		if capacityErr := codexCapacityErrorFromResponseBody(capturedBody); capacityErr != nil {
			capacityErr.StatusCode = capturedStatus
			if capacityErr.StatusCode == 0 {
				capacityErr.StatusCode = http.StatusOK
			}
			attemptLog.IsDegraded = false
			logCodexCapacityFailure(provider.Name, capacityErr)
			finalize(attemptLog, attemptStart)
			return false, capacityErr
		}

		degraded := isCodexDegradedReasoning(attemptLog.ReasoningTokens, tokens)
		attemptLog.IsDegraded = degraded

		// 降智且还能重发：记日志后重发
		if degraded && !isLast {
			fmt.Printf("[Codex降智] Provider %s 第 %d/%d 次请求命中特征值 %v（reasoning=%d），同 provider 重发\n", provider.Name, attempt+1, maxResend+1, tokens, attemptLog.ReasoningTokens)
			finalize(attemptLog, attemptStart)
			time.Sleep(codexDegradationResendInterval)
			continue
		}

		if degraded {
			fmt.Printf("[Codex降智] Provider %s 达到最大重发次数 %d 仍降智，返回降智结果\n", provider.Name, maxResend)
		} else {
			fmt.Printf("[Codex降智] Provider %s 第 %d/%d 次请求未降智（reasoning=%d），返回结果\n", provider.Name, attempt+1, maxResend+1, attemptLog.ReasoningTokens)
		}
		if shouldRewriteNamespaceResponse && !streamResponse {
			rewrittenBody, modified, rewriteErr := RewriteCodexMultiAgentResponse(capturedBody)
			if rewriteErr != nil {
				fmt.Printf("[WARN] Provider %s Codex 多代理 namespace 响应改写失败，继续返回原响应: %v\n", provider.Name, rewriteErr)
			} else if modified > 0 {
				capturedBody = rewrittenBody
				responseModified += modified
			}
		}
		if responseModified > 0 {
			fmt.Printf("[Codex Multi-Agent Namespace] Provider=%s direction=agents->collaboration modified=%d\n", provider.Name, responseModified)
		}
		responseObservation.onSuccess = func() {
			prs.commitCodexSessionAttempt(historyAttempt, &responseObservation)
		}
		if writeErr := writeCapturedResponse(c.Writer, capturedStatus, capturedHeader, capturedBody); writeErr != nil && isClientAbortError(clientCtx, writeErr) {
			attemptLog.SkipLog = true
		} else if codexStreamLacksTerminalEvent(&responseObservation, ProviderKindCodex, endpoint, streamResponse) {
			// 截断：缓冲内容已写给客户端、无法重发；不 commit session，记 provider 失败
			fmt.Printf("[WARN] Provider %s Codex SSE 流截断（json_payloads=%d 无终止事件），记为失败\n", provider.Name, responseObservation.jsonPayloads)
			finalize(attemptLog, attemptStart)
			return true, errStreamTruncated
		} else {
			responseObservation.commitIfSuccessful()
		}
		finalize(attemptLog, attemptStart)
		return true, nil
	}

	return false, fmt.Errorf("codex degradation retry exhausted")
}

// captureCodexStreamingResponse 把 codex 流式响应完整缓冲到内存，逐行解析 usage。
// 字节处理严格镜像 writeStreamingResponse/writeStreamingLine，保证 SSE 拓扑（event:/data:/空行）逐字节保真。
// 不写任何 http.ResponseWriter。缓冲超过 maxBytes 返回 errResponseTooLargeToBuffer（已缓冲内容随返回）。
func captureCodexStreamingResponse(
	resp *xrequest.Response,
	attemptLog *ReqeustLog,
	start time.Time,
	clientCtx context.Context,
	maxBytes int,
	hooks ...xrequest.ResponseHook,
) (int, http.Header, []byte, error) {
	if resp == nil || resp.RawResponse == nil {
		return 0, nil, nil, fmt.Errorf("empty upstream response")
	}
	raw := resp.RawResponse
	if raw.Body != nil {
		defer raw.Body.Close()
	}

	capturedHeader := http.Header{}
	copyStreamingResponseHeaders(capturedHeader, raw.Header)
	status := resp.StatusCode()
	if status == 0 {
		status = http.StatusOK
	}
	if raw.Body == nil {
		return status, capturedHeader, nil, nil
	}

	allHooks := make([]xrequest.ResponseHook, 0, len(hooks)+1)
	allHooks = append(allHooks, ReqeustLogHook(nil, ProviderKindCodex, attemptLog))
	allHooks = append(allHooks, hooks...)
	reader := bufio.NewReader(raw.Body)
	var buf bytes.Buffer
	for {
		if clientCtx != nil && clientCtx.Err() != nil {
			return status, capturedHeader, buf.Bytes(), fmt.Errorf("%w: client disconnected while buffering", errClientAbort)
		}
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			// 镜像 writeStreamingLine：空白行原样保留；非空行经 hook（codex 原样不改字节）。
			originalLine := line
			outputLine := originalLine
			trimmedLine := bytes.TrimRight(line, "\n")
			if len(bytes.TrimSpace(trimmedLine)) > 0 {
				flush := true
				processedLine := trimmedLine
				for _, hook := range allHooks {
					flush, processedLine = hook(processedLine)
					if !flush {
						break
					}
				}
				if flush {
					if len(bytes.TrimSpace(processedLine)) > 0 {
						markFirstTokenDuration(attemptLog, start)
					}
					if bytes.HasSuffix(originalLine, []byte("\n")) {
						processedLine = append(processedLine, '\n')
					}
					outputLine = processedLine
				} else {
					outputLine = nil
				}
			}
			if len(outputLine) > 0 {
				buf.Write(outputLine)
				if maxBytes > 0 && buf.Len() > maxBytes {
					return status, capturedHeader, buf.Bytes(), errResponseTooLargeToBuffer
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return status, capturedHeader, buf.Bytes(), nil
			}
			return status, capturedHeader, buf.Bytes(), fmt.Errorf("error capturing streaming response: %w", readErr)
		}
	}
}

// captureCodexNonStreamingResponse 缓冲 codex 非流式 JSON 响应。
// 非流式 Responses usage 可能位于顶层或 response.usage，统一使用 Codex 解析器。
func captureCodexNonStreamingResponse(resp *xrequest.Response, attemptLog *ReqeustLog) (int, http.Header, []byte, error) {
	if resp == nil || resp.RawResponse == nil {
		return 0, nil, nil, fmt.Errorf("empty upstream response")
	}
	raw := resp.RawResponse
	if raw.Body != nil {
		defer raw.Body.Close()
	}
	body := resp.Bytes()
	status := resp.StatusCode()
	if status == 0 {
		status = http.StatusOK
	}
	capturedHeader := http.Header{}
	copyStreamingResponseHeaders(capturedHeader, raw.Header)
	CodexParseTokenUsageFromResponse(string(body), attemptLog)
	return status, capturedHeader, body, nil
}

// writeCapturedResponse 把缓冲的响应（header/status/body）一次性写给客户端。
func writeCapturedResponse(w http.ResponseWriter, status int, header http.Header, body []byte) error {
	if header != nil {
		for key, values := range header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
	}
	w.WriteHeader(status)
	if len(body) > 0 {
		if _, err := w.Write(body); err != nil {
			return fmt.Errorf("error writing captured response: %w", err)
		}
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

// writeAttemptLog 显式写一条 request_log（含降智/重发字段）。SkipLog=true 时跳过。
func writeAttemptLog(log *ReqeustLog, start time.Time) {
	if log == nil {
		return
	}
	log.DurationSec = time.Since(start).Seconds()
	if log.SkipLog {
		return
	}
	if GlobalDBQueueLogs == nil {
		fmt.Printf("⚠️  写入 request_log 失败: 队列未初始化\n")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := GlobalDBQueueLogs.ExecBatchCtx(ctx, `
		INSERT INTO request_log (
			platform, model, provider, relay_key_id, http_code,
			input_tokens, output_tokens, cache_create_tokens, cache_read_tokens,
			reasoning_tokens, is_stream, duration_sec, first_token_duration_sec, client_ip,
			is_degraded, resend_count, error_message, requested_model, response_model, relay_key_name
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		log.Platform, log.Model, log.Provider, log.RelayKeyID, log.HttpCode,
		log.InputTokens, log.OutputTokens, log.CacheCreateTokens, log.CacheReadTokens,
		log.ReasoningTokens, boolToInt(log.IsStream), log.DurationSec, log.FirstTokenDurationSec, log.ClientIP,
		boolToInt(log.IsDegraded), log.ResendCount, log.ErrorMessage,
		log.RequestedModel, log.ResponseModel, log.RelayKeyName,
	)
	if err != nil {
		fmt.Printf("写入 request_log 失败: %v\n", err)
	}
}
