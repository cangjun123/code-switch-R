package services

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// AvailabilityConfig 可用性监控高级配置
// 在可用性页面的"高级配置"弹窗中设置，可选
type AvailabilityConfig struct {
	TestModel    string `json:"testModel,omitempty"`    // 覆盖默认测试模型
	TestEndpoint string `json:"testEndpoint,omitempty"` // 覆盖默认测试端点
	Timeout      int    `json:"timeout,omitempty"`      // 覆盖默认超时（毫秒）
	MaxTokens    int    `json:"maxTokens,omitempty"`    // 覆盖探测请求 max_tokens；0=平台默认（文本类=1），gpt-image 忽略此字段
	Stream       bool   `json:"stream,omitempty"`       // 探测请求是否流式（仅作用于探活请求，不影响真实转发）
}

type Provider struct {
	// Optional read-only upstream information configuration.
	UpstreamInfo *UpstreamInfoConfig `json:"upstreamInfo,omitempty"`

	ID      int64  `json:"id"` // 修复：使用 int64 支持大 ID 值
	Name    string `json:"name"`
	APIURL  string `json:"apiUrl"`
	APIKey  string `json:"apiKey"`
	Site    string `json:"officialSite"`
	Icon    string `json:"icon"`
	Tint    string `json:"tint"`
	Accent  string `json:"accent"`
	Enabled bool   `json:"enabled"`

	// API 端点路径（可选）- 覆盖平台默认端点
	// 如：GLM 模型需要使用 /v1/chat/completions 而非 /v1/messages
	// 留空则使用平台默认（claude: /v1/messages, codex: /responses）
	APIEndpoint string `json:"apiEndpoint,omitempty"`

	// 模型白名单 - Provider 原生支持的模型名
	// 使用 map 实现 O(1) 查找，向后兼容（omitempty）
	SupportedModels map[string]bool `json:"supportedModels,omitempty"`

	// 模型映射 - 外部模型名 -> Provider 内部模型名
	// 支持精确匹配和通配符（如 "claude-*" -> "anthropic/claude-*"）
	ModelMapping map[string]string `json:"modelMapping,omitempty"`

	// 优先级分组 - 数字越小优先级越高（1-10，默认 1）
	// 使用 omitempty 确保零值不序列化，向后兼容
	Level int `json:"level,omitempty"`

	// ========== 可用性监控字段（新增 v0.5.0） ==========

	// 可用性监控开关 - 在可用性页面配置
	// 启用后才会执行后台健康检查
	AvailabilityMonitorEnabled bool `json:"availabilityMonitorEnabled,omitempty"`

	// 连通性自动拉黑开关 - 在 Provider 编辑页面配置
	// 前置条件：AvailabilityMonitorEnabled 必须为 true
	// 启用后，当健康检查连续失败达到阈值时自动拉黑
	ConnectivityAutoBlacklist bool `json:"connectivityAutoBlacklist,omitempty"`

	// 可用性高级配置 - 可选，在可用性页面的"高级配置"中设置
	AvailabilityConfig *AvailabilityConfig `json:"availabilityConfig,omitempty"`

	// 认证方式 - bearer / x-api-key / 自定义 Header 名
	// 空值时使用平台默认（claude: x-api-key, codex: bearer）
	ConnectivityAuthType string `json:"connectivityAuthType,omitempty"`

	// 上游协议类型 - anthropic / openai_chat / auto
	// anthropic: 上游使用 Anthropic Messages API（默认）
	// openai_chat: 上游使用 OpenAI Compatible API（/responses 或 /chat/completions），自动转换请求/响应格式
	// auto: 根据 APIEndpoint 自动检测（包含 /responses 或 /chat/completions 则为 openai_chat）
	UpstreamProtocol string `json:"upstreamProtocol,omitempty"`

	// OpenAI 接口能力 - auto / responses / chat_completions / both
	// 仅用于 Codex/OpenAI 兼容入口的 provider 选择，不影响 Claude 协议转换。
	// auto: 根据 APIEndpoint 推断；如果未配置 APIEndpoint，则默认视为 both 以保持向后兼容
	// responses: 仅参与 /responses 请求
	// chat_completions: 仅参与 /v1/chat/completions 请求
	// both: 同时参与两种 OpenAI 入口，请保持 APIEndpoint 为空，让 relay 按客户端请求路径透传
	OpenAIEndpointMode string `json:"openAIEndpointMode,omitempty"`

	// Responses instructions 兼容开关
	// 仅用于 Codex/OpenAI Responses 请求。
	// 为 true 时，如果顶层缺少 instructions，则从首个 developer/system message 提升生成 instructions，
	// 用于兼容要求顶层 instructions 的非标准 Responses 上游。
	BridgeResponsesInstructions bool `json:"bridgeResponsesInstructions,omitempty"`

	// Responses store=false 兼容开关
	// 仅用于 Codex/OpenAI Responses 请求。
	// 为 true 时，会显式把顶层 store 设为 false，
	// 用于兼容要求 store 必须为 false 的非标准 Responses 上游。
	ForceResponsesStoreFalse bool `json:"forceResponsesStoreFalse,omitempty"`

	// Codex 多代理 namespace 兼容开关
	// 仅用于 Codex/OpenAI Responses 请求。启用后，上游请求固定执行
	// collaboration -> agents，并仅对实际改写过的请求反向改写响应。
	CodexMultiAgentNamespaceRewrite bool `json:"codexMultiAgentNamespaceRewrite,omitempty"`

	// Responses 丢弃字段列表
	// 仅用于 Codex/OpenAI Responses 请求。
	// 会在转发前移除这些顶层字段，用于兼容不支持对应参数的非标准 Responses 上游。
	DropResponsesFields []string `json:"dropResponsesFields,omitempty"`

	// Images 丢弃字段列表
	// 仅用于 GPT 生图请求。
	// 会在转发前移除这些顶层 JSON 字段或 multipart field，用于兼容不支持对应参数的非标准 Images 上游。
	DropImageFields []string `json:"dropImageFields,omitempty"`

	// 异步生图模式（如 duomiapi / 多米API 的 ?async=true 流程）
	// 仅用于 GPT 生图请求。启用后对客户端完全透明地把异步上游包成同步：
	//   1. 创建任务时自动给上游追加 async=true 查询参数；
	//   2. 收到 {id} 后在服务端轮询 GET {apiUrl}/v1/tasks/{id}（间隔 3s，最长 10 分钟）；
	//   3. 任务 state=succeeded 时把 {data:{images:[{url}]}} 转成 OpenAI 图片格式返回；
	//      state=error 或超时则视为失败，走现有黑名单 + 降级到下一个 Provider 的逻辑。
	ImageAsyncMode bool `json:"imageAsyncMode,omitempty"`

	// CLI 配置 - 供应商编辑弹窗中关联的 CLI 可编辑配置
	// 需要持久化到 provider 配置文件，否则前端保存的自定义字段会在 Go 反序列化时被丢弃。
	CLIConfig map[string]interface{} `json:"cliConfig,omitempty"`

	// Claude WebSearch 兼容开关
	// 仅用于 Claude -> OpenAI Responses 协议适配。
	// 为 true 时，允许把 Claude hosted web_search 工具映射为 Responses API 的 web_search_preview。
	// 默认 false，避免对不支持该工具类型的 OpenAI-compatible 中转盲目透传并触发上游 400。
	SupportsWebSearch bool `json:"supportsWebSearch,omitempty"`

	// 是否支持 /v1/messages/count_tokens 接口
	// 部分上游（如 Chatbox / ISRC）虽然支持 Anthropic Messages API，
	// 但不提供 count_tokens 端点。关闭后中转站会本地估算 token 数，
	// 不再把 count_tokens 请求转发给上游。
	// 默认为 true（即上游支持 count_tokens）。
	SupportsCountTokens *bool `json:"supportsCountTokens,omitempty"`

	// 永不拉黑开关 - 在 Provider 编辑页面配置
	// 为 true 时，拉黑模式下该 provider 永远不会被自动拉黑：
	// 失败不计入连续失败计数，已有的拉黑记录也视作未拉黑。
	// 用于兜底账号：保证拉黑模式全挂时仍有一个可用出口。
	NeverBlacklist bool `json:"neverBlacklist,omitempty"`

	// ========== 渠道并发限制字段 ==========
	// 最大并发请求数（<= 0 表示不限制）
	MaxConcurrency int `json:"maxConcurrency,omitempty"`
	// 达到最大并发时的策略：wait（纯排队等待，超时报 429） / wait_failover（排队超时后切其他渠道） / failover（立即切其他渠道）
	ConcurrencyOverflow string `json:"concurrencyOverflow,omitempty"`
	// 排队等待超时时间（秒）；<= 0 时使用对应策略默认值（wait=60s，wait_failover=15s）
	ConcurrencyWaitSeconds int `json:"concurrencyWaitSeconds,omitempty"`
	// 可选的共享并发组名：非空时跨平台/跨渠道同名组共用同一个并发池
	ConcurrencyGroup string `json:"concurrencyGroup,omitempty"`

	// 计费折算倍率（可选）：nil 表示按官方 1.0x 原价统计；0 表示包月订阅零边际成本；如 0.016 表示按官方价 1.6% 统计实付
	CostMultiplier *float64 `json:"costMultiplier,omitempty"`

	// ========== 旧字段（已废弃，仅用于读取迁移） ==========
	// 这些字段在保存时不再写入，但读取时会自动迁移到新字段

	// [已废弃] 连通性检测开关 - 迁移到 AvailabilityMonitorEnabled
	ConnectivityCheck bool `json:"connectivityCheck,omitempty"`

	// [已废弃] 连通性检测模型 - 迁移到 AvailabilityConfig.TestModel
	ConnectivityTestModel string `json:"connectivityTestModel,omitempty"`

	// [已废弃] 连通性检测端点 - 迁移到 AvailabilityConfig.TestEndpoint
	ConnectivityTestEndpoint string `json:"connectivityTestEndpoint,omitempty"`

	// [已废弃] Responses max_output_tokens 兼容开关 - 迁移到 DropResponsesFields
	DropResponsesMaxOutputTokens bool `json:"dropResponsesMaxOutputTokens,omitempty"`

	// [已废弃] Responses temperature 兼容开关 - 迁移到 DropResponsesFields
	DropResponsesTemperature bool `json:"dropResponsesTemperature,omitempty"`

	// 内部字段：配置验证错误（不持久化）
	configErrors []string `json:"-"`
}

type providerEnvelope struct {
	Providers []Provider `json:"providers"`
}

// providerCacheEntry 缓存一份已解析的 provider 配置及其来源文件的 mtime+size。
// LoadProviders 在转发热路径上每个请求调用，缓存避免重复读文件+JSON 解析。
type providerCacheEntry struct {
	providers []Provider
	modTime   time.Time
	size      int64
}

type ProviderService struct {
	mu               sync.Mutex
	blacklistService *BlacklistService // 可选：改名时用于清理旧 name 的黑名单状态

	// providerCache 按 mtime+size 缓存已解析配置，key 为配置文件绝对路径
	// （而非 kind——测试会切换 HOME，路径 key 天然隔离）。
	// 局限：mtime 粒度（1-2s）内、且 size 不变的外部改写理论探测不到，
	// 与 GeminiService 的既有内存缓存同等风险；进程内写路径均主动失效。
	cacheMu       sync.Mutex
	providerCache map[string]providerCacheEntry

	// onSaved 在 provider 列表成功落盘后调用（仍持有 mu，回调内不得再调用本服务的加锁方法）。
	// 用于清理已删除供应商的专属 relay key。
	onSaved func(kind string, providers []Provider)

	// gemini Gemini 供应商存储在 GeminiService 中；注入后 LoadProviders/SaveProviders("gemini")
	// 通过它读写通用 Provider 视图，使可用性监控、连通性测试等共享逻辑覆盖 Gemini。
	geminiMu sync.RWMutex
	gemini   geminiProviderSource
}

// geminiProviderSource 由 GeminiService 实现
type geminiProviderSource interface {
	ProvidersAsProviders() []Provider
	ApplyProviderUpdates(providers []Provider) error
}

// SetGeminiSource 注入 Gemini 供应商来源
func (ps *ProviderService) SetGeminiSource(source geminiProviderSource) {
	ps.geminiMu.Lock()
	defer ps.geminiMu.Unlock()
	ps.gemini = source
}

func (ps *ProviderService) geminiSource() geminiProviderSource {
	ps.geminiMu.RLock()
	defer ps.geminiMu.RUnlock()
	return ps.gemini
}

func isGeminiKind(kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), ProviderKindGemini)
}

func NewProviderService() *ProviderService {
	return &ProviderService{
		providerCache: make(map[string]providerCacheEntry),
	}
}

// SetProvidersSavedHook 注册 provider 列表保存成功后的回调。
func (ps *ProviderService) SetProvidersSavedHook(hook func(kind string, providers []Provider)) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.onSaved = hook
}

// SetBlacklistService 注入黑名单服务。可选依赖：为 nil 时改名仍允许，
// 只是不清理旧 name 的黑名单状态（便于测试时独立构造 ProviderService）。
func (ps *ProviderService) SetBlacklistService(bs *BlacklistService) {
	ps.blacklistService = bs
}

func (ps *ProviderService) Start() error { return nil }
func (ps *ProviderService) Stop() error  { return nil }

func providerFilePath(kind string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".code-switch")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var filename string
	switch strings.ToLower(kind) {
	case "claude", "claude-code", "claude_code":
		filename = "claude-code.json"
	case "codex":
		filename = "codex.json"
	case "gpt-image", "gpt_image", "gptimage":
		filename = "gpt-image.json"
	default:
		// 支持自定义 CLI 工具的供应商存储：custom:{tool-id}
		if strings.HasPrefix(kind, "custom:") {
			toolId := strings.TrimPrefix(kind, "custom:")
			if toolId == "" {
				return "", fmt.Errorf("invalid custom provider kind: %s", kind)
			}
			// 存储在 providers 子目录下
			providersDir := filepath.Join(dir, "providers")
			if err := os.MkdirAll(providersDir, 0o755); err != nil {
				return "", err
			}
			return filepath.Join(providersDir, toolId+".json"), nil
		}
		return "", fmt.Errorf("unknown provider type: %s", kind)
	}
	return filepath.Join(dir, filename), nil
}

func (ps *ProviderService) SaveProviders(kind string, providers []Provider) error {
	if isGeminiKind(kind) {
		source := ps.geminiSource()
		if source == nil {
			return fmt.Errorf("unknown provider type: %s", kind)
		}
		return source.ApplyProviderUpdates(providers)
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.saveProvidersLocked(kind, providers)
}

// loadProvidersRaw 原样读取配置文件（不迁移、不保存）
// 用于内部需要读取现有配置但不触发迁移的场景（如名称校验）
func (ps *ProviderService) loadProvidersRaw(kind string) ([]Provider, error) {
	path, err := providerFilePath(kind)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var envelope providerEnvelope
	if len(data) == 0 {
		return []Provider{}, nil
	}

	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}

	return envelope.Providers, nil
}

// saveProvidersLocked 内部保存方法，调用方必须已持有锁
func (ps *ProviderService) saveProvidersLocked(kind string, providers []Provider) error {
	path, err := providerFilePath(kind)
	if err != nil {
		return err
	}

	// 加载现有配置，用于检查 name 是否被修改
	// 使用原样读取，避免触发迁移导致死锁
	existingProviders, err := ps.loadProvidersRaw(kind)
	if err != nil {
		return err
	}
	nameByID := make(map[int64]string, len(existingProviders))
	for _, p := range existingProviders {
		nameByID[p.ID] = p.Name
	}

	// 统计本次提交中各 name（trim 后）出现次数，用于改名时的重名校验
	nameCount := make(map[string]int, len(providers))
	for i := range providers {
		nameCount[strings.TrimSpace(providers[i].Name)]++
	}

	// 待重置黑名单的 name 集合（同 platform 内 name 唯一）。
	// 改名：清“旧 name”（已弃用）+ 清“新 name”（可能是历史同名供应商的黑名单残留）。
	// 新建：清“新 name”（同上）。
	// 黑名单以 name 为键，残留行会让新/改名供应商继承历史拉黑状态（甚至被立即拉黑），必须清除。
	platform := RelayPlatformForKind(kind)
	blacklistResets := make(map[string]struct{})

	// 验证每个 provider 的配置，并清除旧字段
	validationErrors := make([]string, 0)
	for i := range providers {
		p := &providers[i]
		newName := strings.TrimSpace(p.Name)

		if oldName, ok := nameByID[p.ID]; ok {
			// 已有 provider：仅在 name 变化时处理
			if oldName != newName {
				if newName == "" {
					return fmt.Errorf("provider id %d 的 name 不能为空", p.ID)
				}
				if nameCount[newName] > 1 {
					return fmt.Errorf("name %q 已被其它供应商占用，不能改名为此名称", newName)
				}
				blacklistResets[oldName] = struct{}{} // 清旧 name
				blacklistResets[newName] = struct{}{} // 清新 name（历史同名残留）
			}
		} else if newName != "" {
			// 新建 provider：清新 name，避免继承历史同名供应商的黑名单残留
			blacklistResets[newName] = struct{}{}
		}

		// 验证模型配置
		if errs := p.ValidateConfiguration(); len(errs) > 0 {
			for _, errMsg := range errs {
				validationErrors = append(validationErrors, fmt.Sprintf("[%s] %s", p.Name, errMsg))
			}
		}

		// 清除旧连通性字段，确保保存时不再写入
		p.clearLegacyFields()
	}

	// 如果有验证错误，返回汇总错误
	if len(validationErrors) > 0 {
		return fmt.Errorf("配置验证失败：\n  - %s", strings.Join(validationErrors, "\n  - "))
	}

	data, err := json.MarshalIndent(providerEnvelope{Providers: providers}, "", "  ")
	if err != nil {
		return err
	}

	tmp := path + ".tmp"
	// Restrict a leftover temporary file before writing account credentials.
	if err := os.Chmod(tmp, 0o600); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}

	// 主动失效缓存（换 inode 后 mtime+size 比对也会 miss，此处双保险）
	ps.invalidateProviderCache(path)

	// 清理相关 name 的黑名单状态：改名清“旧+新 name”，新建清“新 name”。
	// request_log / health_check_history 按约定保留（以旧 name 孤儿留存，按保留期过期）。
	if ps.blacklistService != nil {
		for name := range blacklistResets {
			if err := ps.blacklistService.ResetProviderBlacklist(platform, name); err != nil {
				log.Printf("[ProviderService] 清理黑名单状态失败 (%s/%s): %v", platform, name, err)
			}
		}
	}

	if ps.onSaved != nil {
		ps.onSaved(kind, providers)
	}

	return nil
}

// cachedProvidersLocked 返回缓存的 providers（调用方必须已持有 cacheMu）。
func (ps *ProviderService) cachedProvidersLocked(path string, info os.FileInfo) ([]Provider, bool) {
	entry, ok := ps.providerCache[path]
	if !ok || !entry.modTime.Equal(info.ModTime()) || entry.size != info.Size() {
		return nil, false
	}
	return entry.providers, true
}

// updateCache 写入缓存条目。写回/外部并发修改会改变 mtime，
// 因此重新 os.Stat（在锁外执行）而不是复用加载前的旧 info。
func (ps *ProviderService) updateCache(path string, providers []Provider) {
	info, err := os.Stat(path)
	if err != nil {
		return
	}
	ps.cacheMu.Lock()
	ps.providerCache[path] = providerCacheEntry{
		providers: providers,
		modTime:   info.ModTime(),
		size:      info.Size(),
	}
	ps.cacheMu.Unlock()
}

// invalidateProviderCache 主动失效某个配置文件的缓存条目。
func (ps *ProviderService) invalidateProviderCache(path string) {
	ps.cacheMu.Lock()
	delete(ps.providerCache, path)
	ps.cacheMu.Unlock()
}

func (ps *ProviderService) LoadProviders(kind string) ([]Provider, error) {
	if isGeminiKind(kind) {
		source := ps.geminiSource()
		if source == nil {
			return nil, nil // 未注入 GeminiService（如独立测试）时视为无 Gemini 供应商
		}
		return source.ProvidersAsProviders(), nil
	}
	path, err := providerFilePath(kind)
	if err != nil {
		return nil, err
	}

	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			ps.invalidateProviderCache(path)
			return nil, nil
		}
		return nil, err
	}

	// mtime+size 命中则直接返回缓存的浅拷贝（元素是值类型 struct，
	// 拷贝隔离调用方对元素的修改；append 的底层数组也是全新的）
	ps.cacheMu.Lock()
	cached, hit := ps.cachedProvidersLocked(path, info)
	ps.cacheMu.Unlock()
	if hit {
		return append([]Provider(nil), cached...), nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			ps.invalidateProviderCache(path)
			return nil, nil
		}
		return nil, err
	}

	var envelope providerEnvelope
	if len(data) == 0 {
		return []Provider{}, nil
	}

	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}

	// 执行字段迁移：将旧字段值迁移到新字段
	migrated := false
	for i := range envelope.Providers {
		if envelope.Providers[i].migrateFromLegacy() {
			migrated = true
		}
	}

	// 如果有迁移，记录日志并持久化到磁盘
	if migrated {
		fmt.Printf("[ProviderService] 已从旧配置迁移兼容字段 (kind=%s)\n", kind)
		// 自动保存迁移后的配置（使用带锁的保存方法避免死锁）
		ps.mu.Lock()
		err := ps.saveProvidersLocked(kind, envelope.Providers)
		ps.mu.Unlock()

		if err != nil {
			log.Printf("[ProviderService] 迁移后写入失败: %v\n", err)
		} else {
			fmt.Printf("[ProviderService] 迁移后的配置已保存到磁盘 (kind=%s)\n", kind)
		}
	}

	ps.updateCache(path, envelope.Providers)
	return append([]Provider(nil), envelope.Providers...), nil
}

// IsNeverBlacklist 检查指定 provider 是否设置了"永不拉黑"。
// platform 为黑名单/relay 使用的 platform 值（claude/codex/gpt-image/...），
// 与文件 kind 的差异由 providerFilePath 内部归一化处理。
// 查不到 provider（如已删除、gemini 等无配置文件的来源）时返回 false（安全兜底）。
// 走 LoadProviders 的 mtime 缓存，热路径开销可忽略。
func (ps *ProviderService) IsNeverBlacklist(platform string, providerName string) bool {
	providers, err := ps.LoadProviders(platform)
	if err != nil {
		return false
	}
	for _, p := range providers {
		if p.Name == providerName {
			return p.NeverBlacklist
		}
	}
	return false
}

// loadProvidersNoLock 内部加载方法，在持有锁的情况下调用（避免递归加锁）
// 执行配置加载和迁移，如有迁移则直接保存（不再加锁）
// 仅在已持有 ps.mu 锁的上下文中调用（如 DuplicateProvider）
func (ps *ProviderService) loadProvidersNoLock(kind string) ([]Provider, error) {
	path, err := providerFilePath(kind)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var envelope providerEnvelope
	if len(data) == 0 {
		return []Provider{}, nil
	}

	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}

	// 执行字段迁移（但不保存，避免在持锁时再次加锁）
	migrated := false
	for i := range envelope.Providers {
		if envelope.Providers[i].migrateFromLegacy() {
			migrated = true
		}
	}

	if migrated {
		fmt.Printf("[ProviderService] 已从旧配置迁移兼容字段 (kind=%s, 锁内模式)\n", kind)
		// 在锁内模式下，直接保存而不再加锁
		if err := ps.saveProvidersLocked(kind, envelope.Providers); err != nil {
			log.Printf("[ProviderService] 锁内迁移保存失败: %v\n", err)
		}
	}

	return envelope.Providers, nil
}

// migrateFromLegacy 将旧连通性字段迁移到新可用性字段
// 返回 true 表示发生了迁移
func (p *Provider) migrateFromLegacy() bool {
	migrated := false

	// 迁移 ConnectivityCheck -> AvailabilityMonitorEnabled
	// 仅当新字段未设置（false）且旧字段已设置（true）时迁移
	if p.ConnectivityCheck && !p.AvailabilityMonitorEnabled {
		p.AvailabilityMonitorEnabled = true
		migrated = true
	}

	// 迁移测试模型和端点到 AvailabilityConfig
	if p.ConnectivityTestModel != "" || p.ConnectivityTestEndpoint != "" {
		if p.AvailabilityConfig == nil {
			p.AvailabilityConfig = &AvailabilityConfig{}
		}
		// 仅当新字段为空时才从旧字段迁移
		if p.AvailabilityConfig.TestModel == "" && p.ConnectivityTestModel != "" {
			p.AvailabilityConfig.TestModel = p.ConnectivityTestModel
			migrated = true
		}
		if p.AvailabilityConfig.TestEndpoint == "" && p.ConnectivityTestEndpoint != "" {
			p.AvailabilityConfig.TestEndpoint = p.ConnectivityTestEndpoint
			migrated = true
		}
	}

	normalizedFields := NormalizeResponsesDropFields(p.DropResponsesFields)
	effectiveFields := NormalizeResponsesDropFields(append([]string{}, p.DropResponsesFields...))
	if p.DropResponsesMaxOutputTokens {
		effectiveFields = NormalizeResponsesDropFields(append(effectiveFields, responsesDropFieldMaxOutputTokens))
	}
	if p.DropResponsesTemperature {
		effectiveFields = NormalizeResponsesDropFields(append(effectiveFields, responsesDropFieldTemperature))
	}
	if len(normalizedFields) != len(effectiveFields) || strings.Join(normalizedFields, "\n") != strings.Join(effectiveFields, "\n") {
		p.DropResponsesFields = effectiveFields
		migrated = true
	}

	return migrated
}

// clearLegacyFields 清除旧字段值，使其在序列化时被 omitempty 跳过
func (p *Provider) clearLegacyFields() {
	p.DropResponsesFields = p.GetResponsesDropFields()
	p.DropImageFields = p.GetImageDropFields()
	p.ConnectivityCheck = false
	p.ConnectivityTestModel = ""
	p.ConnectivityTestEndpoint = ""
	p.DropResponsesMaxOutputTokens = false
	p.DropResponsesTemperature = false
	// 注意：ConnectivityAuthType 现在是活跃字段，不再清除
}

func (p *Provider) GetResponsesDropFields() []string {
	fields := append([]string{}, p.DropResponsesFields...)
	if p.DropResponsesMaxOutputTokens {
		fields = append(fields, responsesDropFieldMaxOutputTokens)
	}
	if p.DropResponsesTemperature {
		fields = append(fields, responsesDropFieldTemperature)
	}
	return NormalizeResponsesDropFields(fields)
}

func (p *Provider) GetImageDropFields() []string {
	return NormalizeImageDropFields(p.DropImageFields)
}

func (p *Provider) ShouldDropResponsesField(field string) bool {
	normalizedField := normalizeResponsesDropFieldName(field)
	if normalizedField == "" {
		return false
	}
	for _, candidate := range p.GetResponsesDropFields() {
		if candidate == normalizedField {
			return true
		}
	}
	return false
}

// DuplicateProvider 复制供应商配置，生成新的副本
// 返回新创建的 Provider 对象
func (ps *ProviderService) DuplicateProvider(kind string, sourceID int64) (*Provider, error) {
	// 1. 先加锁，避免并发修改
	ps.mu.Lock()
	defer ps.mu.Unlock()

	// 2. 加载现有配置（在锁内完成，确保数据一致性）
	// 注意：LoadProviders 内部可能触发迁移保存，会再次尝试加锁导致死锁
	// 因此使用不加锁的内部加载逻辑
	providers, err := ps.loadProvidersNoLock(kind)
	if err != nil {
		return nil, fmt.Errorf("加载供应商配置失败: %w", err)
	}

	// 3. 查找源供应商
	var source *Provider
	for i := range providers {
		if providers[i].ID == sourceID {
			source = &providers[i]
			break
		}
	}
	if source == nil {
		return nil, fmt.Errorf("未找到 ID 为 %d 的供应商", sourceID)
	}

	// 4. 生成新 ID（当前最大 ID + 1）
	maxID := int64(0)
	for _, p := range providers {
		if p.ID > maxID {
			maxID = p.ID
		}
	}
	newID := maxID + 1

	// 5. 克隆配置（深拷贝）
	cloned := &Provider{
		ID:                              newID,
		Name:                            source.Name + " (副本)",
		APIURL:                          source.APIURL,
		APIKey:                          source.APIKey,
		Site:                            source.Site,
		Icon:                            source.Icon,
		Tint:                            source.Tint,
		Accent:                          source.Accent,
		Enabled:                         false, // 默认禁用，避免与源供应商冲突
		Level:                           source.Level,
		APIEndpoint:                     source.APIEndpoint,                 // 复制端点配置
		UpstreamProtocol:                source.UpstreamProtocol,            // 复制上游协议配置
		OpenAIEndpointMode:              source.OpenAIEndpointMode,          // 复制 OpenAI 接口能力配置
		BridgeResponsesInstructions:     source.BridgeResponsesInstructions, // 复制 Responses instructions 兼容开关
		ForceResponsesStoreFalse:        source.ForceResponsesStoreFalse,    // 复制 Responses store=false 兼容开关
		CodexMultiAgentNamespaceRewrite: source.CodexMultiAgentNamespaceRewrite,
		DropResponsesFields:             append([]string{}, source.GetResponsesDropFields()...),
		DropImageFields:                 append([]string{}, source.GetImageDropFields()...),
		CLIConfig:                       cloneStringAnyMap(source.CLIConfig),
		SupportsWebSearch:               source.SupportsWebSearch,    // 复制 WebSearch 兼容开关
		SupportsCountTokens:             source.SupportsCountTokens,  // 复制 count_tokens 支持开关
		ConnectivityAuthType:            source.ConnectivityAuthType, // 复制认证方式
		// 可用性监控配置
		AvailabilityMonitorEnabled: source.AvailabilityMonitorEnabled,
		ConnectivityAutoBlacklist:  false, // 副本默认关闭自动拉黑
		NeverBlacklist:             false, // 副本默认关闭永不拉黑
		MaxConcurrency:             source.MaxConcurrency,
		ConcurrencyOverflow:        source.ConcurrencyOverflow,
		ConcurrencyWaitSeconds:     source.ConcurrencyWaitSeconds,
		ConcurrencyGroup:           source.ConcurrencyGroup,
	}

	if source.UpstreamInfo != nil {
		info := *source.UpstreamInfo
		cloned.UpstreamInfo = &info
	}

	// 6. 深拷贝 map（避免共享引用）
	if source.SupportedModels != nil {
		cloned.SupportedModels = make(map[string]bool, len(source.SupportedModels))
		for k, v := range source.SupportedModels {
			cloned.SupportedModels[k] = v
		}
	}

	// 深拷贝 AvailabilityConfig
	if source.AvailabilityConfig != nil {
		cloned.AvailabilityConfig = &AvailabilityConfig{
			TestModel:    source.AvailabilityConfig.TestModel,
			TestEndpoint: source.AvailabilityConfig.TestEndpoint,
			Timeout:      source.AvailabilityConfig.Timeout,
		}
	}

	if source.ModelMapping != nil {
		cloned.ModelMapping = make(map[string]string, len(source.ModelMapping))
		for k, v := range source.ModelMapping {
			cloned.ModelMapping[k] = v
		}
	}

	// 7. 添加到列表并保存（使用内部方法避免死锁）
	providers = append(providers, *cloned)
	if err := ps.saveProvidersLocked(kind, providers); err != nil {
		return nil, fmt.Errorf("保存副本失败: %w", err)
	}

	return cloned, nil
}

func cloneStringAnyMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}

	data, err := json.Marshal(src)
	if err == nil {
		var dst map[string]interface{}
		if err := json.Unmarshal(data, &dst); err == nil {
			return dst
		}
	}

	dst := make(map[string]interface{}, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// IsModelSupported 检查 provider 是否支持指定的模型
// 支持条件：1) 模型在 SupportedModels 中（精确或通配符匹配）
//  2. 模型在 ModelMapping 的 key 中（精确或通配符匹配）
func (p *Provider) IsModelSupported(modelName string) bool {
	// 向后兼容：如果未配置白名单和映射，假设支持所有模型
	if (p.SupportedModels == nil || len(p.SupportedModels) == 0) &&
		(p.ModelMapping == nil || len(p.ModelMapping) == 0) {
		return true
	}

	// 场景 A：Provider 原生支持该模型（精确匹配）
	if p.SupportedModels != nil && p.SupportedModels[modelName] {
		return true
	}

	// 场景 A+：Provider 原生支持该模型（通配符匹配）
	if p.SupportedModels != nil {
		for supportedModel := range p.SupportedModels {
			if matchWildcard(supportedModel, modelName) {
				return true
			}
		}
	}

	// 场景 B：Provider 通过映射支持该模型（精确匹配）
	if p.ModelMapping != nil {
		if _, exists := p.ModelMapping[modelName]; exists {
			return true
		}

		// 场景 B+：通过通配符映射支持
		for pattern := range p.ModelMapping {
			if matchWildcard(pattern, modelName) {
				return true
			}
		}
	}

	// 场景 C：不支持
	return false
}

// GetEffectiveModel 获取实际应该使用的模型名
// 如果存在映射（精确或通配符），返回映射后的模型名；否则返回原模型名
func (p *Provider) GetEffectiveModel(requestedModel string) string {
	if p.ModelMapping == nil || len(p.ModelMapping) == 0 {
		return requestedModel
	}

	// 优先查找精确映射
	if mappedModel, exists := p.ModelMapping[requestedModel]; exists {
		return mappedModel
	}

	// 查找通配符映射：多个模式同时命中时取最具体的（字面字符最多），
	// 并以模式字符串排序兜底，避免 map 随机遍历导致每次请求映射结果不同
	bestPattern := ""
	for pattern := range p.ModelMapping {
		if !matchWildcard(pattern, requestedModel) {
			continue
		}
		if bestPattern == "" || moreSpecificWildcard(pattern, bestPattern) {
			bestPattern = pattern
		}
	}
	if bestPattern != "" {
		return applyWildcardMapping(bestPattern, p.ModelMapping[bestPattern], requestedModel)
	}

	// 无映射，返回原模型名
	return requestedModel
}

// GetEffectiveEndpoint 获取有效的 API 端点
// 优先使用用户配置的端点，否则使用平台默认
func (p *Provider) GetEffectiveEndpoint(defaultEndpoint string) string {
	ep := strings.TrimSpace(p.APIEndpoint)
	if ep == "" {
		return defaultEndpoint
	}

	// 校验：必须是相对路径，不能是完整 URL
	if strings.HasPrefix(ep, "http://") || strings.HasPrefix(ep, "https://") {
		log.Printf("[Provider] 警告: apiEndpoint 应该是相对路径（如 /v1/chat/completions），而非完整 URL: %s，使用默认端点", ep)
		return defaultEndpoint
	}

	// 确保以 / 开头
	if !strings.HasPrefix(ep, "/") {
		ep = "/" + ep
	}

	return ep
}

// UpstreamProtocolType 上游协议类型
type UpstreamProtocolType string

const (
	// UpstreamProtocolAnthropic Anthropic Messages API（默认）
	UpstreamProtocolAnthropic UpstreamProtocolType = "anthropic"
	// UpstreamProtocolOpenAIChat OpenAI Compatible API（/responses 或 /chat/completions）
	UpstreamProtocolOpenAIChat UpstreamProtocolType = "openai_chat"
	// UpstreamProtocolAuto 自动检测
	UpstreamProtocolAuto UpstreamProtocolType = "auto"
)

type OpenAIEndpointModeType string

const (
	OpenAIEndpointModeAuto            OpenAIEndpointModeType = "auto"
	OpenAIEndpointModeResponses       OpenAIEndpointModeType = "responses"
	OpenAIEndpointModeChatCompletions OpenAIEndpointModeType = "chat_completions"
	OpenAIEndpointModeBoth            OpenAIEndpointModeType = "both"
)

// GetUpstreamProtocol 获取上游协议类型
// 空值或无效值默认返回 anthropic
func (p *Provider) GetUpstreamProtocol() UpstreamProtocolType {
	protocol := strings.TrimSpace(strings.ToLower(p.UpstreamProtocol))
	switch protocol {
	case "openai_chat", "openai-chat", "openai":
		return UpstreamProtocolOpenAIChat
	case "auto":
		return UpstreamProtocolAuto
	default:
		return UpstreamProtocolAnthropic
	}
}

// DetectUpstreamProtocol 根据端点自动检测上游协议
// 用于 auto 模式的启发式判断
func DetectUpstreamProtocol(endpoint string) UpstreamProtocolType {
	ep := strings.ToLower(endpoint)
	// 检测 OpenAI Compatible 端点
	if strings.Contains(ep, "/chat/completions") || strings.Contains(ep, "/responses") {
		return UpstreamProtocolOpenAIChat
	}
	// 默认 Anthropic
	return UpstreamProtocolAnthropic
}

func normalizeOpenAIEndpointMode(mode string) OpenAIEndpointModeType {
	switch strings.TrimSpace(strings.ToLower(mode)) {
	case "", "auto":
		return OpenAIEndpointModeAuto
	case "responses", "response":
		return OpenAIEndpointModeResponses
	case "chat_completions", "chat-completions", "chatcompletions":
		return OpenAIEndpointModeChatCompletions
	case "both", "all":
		return OpenAIEndpointModeBoth
	default:
		return OpenAIEndpointModeAuto
	}
}

func classifyOpenAIEndpoint(endpoint string) OpenAIEndpointModeType {
	ep := strings.ToLower(strings.TrimSpace(endpoint))
	switch {
	case strings.Contains(ep, "/responses"):
		return OpenAIEndpointModeResponses
	case strings.Contains(ep, "/chat/completions"):
		return OpenAIEndpointModeChatCompletions
	default:
		return ""
	}
}

// GetOpenAIEndpointMode 获取 provider 声明的 OpenAI 入口能力。
// 未显式配置时会根据 APIEndpoint 推断；若仍无法推断，则默认 both 以保持旧配置可用。
func (p *Provider) GetOpenAIEndpointMode() OpenAIEndpointModeType {
	mode := normalizeOpenAIEndpointMode(p.OpenAIEndpointMode)
	if mode != OpenAIEndpointModeAuto {
		return mode
	}

	if inferred := classifyOpenAIEndpoint(p.APIEndpoint); inferred != "" {
		return inferred
	}

	return OpenAIEndpointModeBoth
}

// SupportsOpenAIEndpoint 判断 provider 是否应该参与指定 OpenAI 入口。
func (p *Provider) SupportsOpenAIEndpoint(endpoint string) bool {
	requested := classifyOpenAIEndpoint(endpoint)
	if requested == "" {
		return true
	}

	mode := p.GetOpenAIEndpointMode()
	switch requested {
	case OpenAIEndpointModeResponses:
		return mode == OpenAIEndpointModeResponses || mode == OpenAIEndpointModeBoth
	case OpenAIEndpointModeChatCompletions:
		return mode == OpenAIEndpointModeChatCompletions || mode == OpenAIEndpointModeBoth
	default:
		return true
	}
}

// ResolveOpenAIUpstreamEndpoint 解析 OpenAI 兼容请求应命中的上游端点。
func (p *Provider) ResolveOpenAIUpstreamEndpoint(routeEndpoint string) string {
	requested := classifyOpenAIEndpoint(routeEndpoint)
	if requested == "" {
		return p.GetEffectiveEndpoint(routeEndpoint)
	}

	mode := p.GetOpenAIEndpointMode()
	if strings.TrimSpace(p.APIEndpoint) != "" {
		effective := p.GetEffectiveEndpoint(routeEndpoint)
		if mode == OpenAIEndpointModeBoth && classifyOpenAIEndpoint(effective) != "" {
			return routeEndpoint
		}
		return effective
	}

	switch mode {
	case OpenAIEndpointModeResponses:
		return "/responses"
	case OpenAIEndpointModeChatCompletions:
		return "/v1/chat/completions"
	default:
		return routeEndpoint
	}
}

// ResolveUpstreamProtocol 解析最终的上游协议
// 如果是 auto 模式，根据端点自动检测
func (p *Provider) ResolveUpstreamProtocol(effectiveEndpoint string) UpstreamProtocolType {
	protocol := p.GetUpstreamProtocol()
	if protocol == UpstreamProtocolAuto {
		return DetectUpstreamProtocol(effectiveEndpoint)
	}
	return protocol
}

// ValidateConfiguration 验证 provider 的模型配置
// 返回验证错误列表（空则表示验证通过）
func (p *Provider) ValidateConfiguration() []string {
	errors := make([]string, 0)

	// 规则 1：ModelMapping 的 value 必须在 SupportedModels 中
	// 仅当两者都有实际内容时才校验（空 map 不触发校验）
	if len(p.ModelMapping) > 0 && len(p.SupportedModels) > 0 {
		for externalModel, internalModel := range p.ModelMapping {
			// 检查是否为通配符映射
			if strings.Contains(internalModel, "*") {
				// 通配符映射暂不验证（需要具体请求才能展开）
				continue
			}

			// 精确映射需要验证
			supported := false
			if p.SupportedModels[internalModel] {
				supported = true
			} else {
				// 检查通配符白名单
				for supportedPattern := range p.SupportedModels {
					if matchWildcard(supportedPattern, internalModel) {
						supported = true
						break
					}
				}
			}

			if !supported {
				errors = append(errors, fmt.Sprintf(
					"模型映射无效：'%s' -> '%s'，目标模型 '%s' 不在 supportedModels 中",
					externalModel, internalModel, internalModel,
				))
			}
		}
	}

	// 允许仅配置 modelMapping（无 supportedModels 时不阻塞保存）
	// 用户可能只想映射模型名，不需要白名单过滤

	// 规则 3 移除：自映射不会破坏功能，最多是无效配置，不阻塞保存

	// 规则 4：OpenAI 接口能力与固定 APIEndpoint 不应相互矛盾
	configuredMode := normalizeOpenAIEndpointMode(p.OpenAIEndpointMode)
	endpointMode := classifyOpenAIEndpoint(p.APIEndpoint)
	if endpointMode != "" {
		switch configuredMode {
		case OpenAIEndpointModeResponses:
			if endpointMode != OpenAIEndpointModeResponses {
				errors = append(errors, "OpenAI 接口能力配置为 responses，但 API Endpoint 指向了 /v1/chat/completions")
			}
		case OpenAIEndpointModeChatCompletions:
			if endpointMode != OpenAIEndpointModeChatCompletions {
				errors = append(errors, "OpenAI 接口能力配置为 chat_completions，但 API Endpoint 指向了 /responses")
			}
		}
	}

	p.configErrors = errors
	return errors
}

// matchWildcard 通配符匹配函数
// 支持 * 通配符，如 "claude-*" 匹配 "claude-sonnet-4"
// moreSpecificWildcard 判断通配符模式 a 是否比 b 更具体（字面字符更多；相同时按字典序，保证确定性）
func moreSpecificWildcard(a, b string) bool {
	literalA := len(strings.ReplaceAll(a, "*", ""))
	literalB := len(strings.ReplaceAll(b, "*", ""))
	if literalA != literalB {
		return literalA > literalB
	}
	return a < b
}

func matchWildcard(pattern, text string) bool {
	// 如果没有通配符，使用精确匹配
	if !strings.Contains(pattern, "*") {
		return pattern == text
	}

	// 简化实现：只支持单个 * 通配符
	parts := strings.Split(pattern, "*")
	if len(parts) == 2 {
		// 前缀 + * 或 * + 后缀
		prefix, suffix := parts[0], parts[1]
		return strings.HasPrefix(text, prefix) && strings.HasSuffix(text, suffix)
	}

	// 多个 * 的情况（更复杂，暂不支持）
	return false
}

// applyWildcardMapping 应用通配符映射
// 将 pattern 中的 * 匹配部分替换到 replacement 的 * 位置
// 示例: pattern="claude-*", replacement="anthropic/claude-*", input="claude-sonnet-4"
//
//	输出: "anthropic/claude-sonnet-4"
func applyWildcardMapping(pattern, replacement, input string) string {
	// 如果 pattern 或 replacement 没有通配符，直接返回 replacement
	if !strings.Contains(pattern, "*") || !strings.Contains(replacement, "*") {
		return replacement
	}

	// 提取通配符匹配的部分
	parts := strings.Split(pattern, "*")
	if len(parts) != 2 {
		return replacement // 不支持多个通配符
	}

	prefix, suffix := parts[0], parts[1]

	// 验证 input 确实匹配 pattern
	if !strings.HasPrefix(input, prefix) || !strings.HasSuffix(input, suffix) {
		return replacement
	}

	// 提取中间部分
	wildcardPart := input[len(prefix) : len(input)-len(suffix)]

	// 替换 replacement 中的 *
	return strings.Replace(replacement, "*", wildcardPart, 1)
}
