// Package modeltrace 实现基于数字分布指纹的多家族模型归因检测。
// 算法与多家族参考库移植自 Dubias / lmfpd (MIT License, https://github.com/Ikaleio/dubias)，
// 采用 shared-detector-v2 多视图频率 + 位置核 + 序列转移判别器，覆盖 GPT（含 6.1/6.2/6.3）、
// Claude、Gemini、DeepSeek、Qwen、Grok、GLM、Kimi 等 16 个模型家族共 80+ 模型。
package modeltrace

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed shared_detector.bin.gz
var detectorFileGZ []byte

//go:embed models.json
var detectorModelsJSON []byte

const (
	ValueMin            = 1
	ValueMax            = 355
	Dimension           = ValueMax - ValueMin + 1
	Alpha               = 0.5
	MinimumValidNumbers = 80
	RecommendedQueries  = 3
)

// BankModel 指纹库中的单个模型元数据
type BankModel struct {
	ID            string `json:"id"`
	DisplayName   string `json:"display_name"`
	Family        string `json:"family"`
	FamilyName    string `json:"family_name"`
	ResponseCount int    `json:"response_count"`
}

// ModelOption 前端选择器使用的可选模型项（字段顺序需与 services.ModelTraceModelOption 对齐）
type ModelOption struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Family      string `json:"family"`
	FamilyName  string `json:"familyName"`
}

type meanScale struct {
	mean, scale []float64
}

type featureBank struct {
	featureMean, featureScale []float64
	nuisanceBasis, centroids  [][]float64
	environmentCentroids      [][][]float64
}

type positionalHead struct {
	params  []meanScale
	weights [][]float64
	bias    []float64
}

type calibrationHead struct {
	Schema  string  `json:"schema"`
	Method  string  `json:"method"`
	Tau     float64 `json:"tau"`
	Binding *struct {
		BaseSHA256      string   `json:"base_sha256"`
		ReferenceSHA256 string   `json:"reference_sha256"`
		ModelIDs        []string `json:"model_ids"`
	} `json:"binding"`
}

type f32Ref struct {
	offset, n int
	empty     bool
}

func (r *f32Ref) UnmarshalJSON(data []byte) error {
	var plain []float64
	if json.Unmarshal(data, &plain) == nil {
		if len(plain) > 0 {
			return errors.New("unencoded float array")
		}
		r.empty = true
		return nil
	}
	var ref struct {
		Offset *int `json:"$f32"`
		N      int  `json:"n"`
	}
	if err := json.Unmarshal(data, &ref); err != nil {
		return err
	}
	if ref.Offset == nil || *ref.Offset < 0 || ref.N < 0 {
		return errors.New("invalid float reference")
	}
	r.offset, r.n = *ref.Offset, ref.N
	return nil
}

type rawMeanScale struct {
	Mean  f32Ref `json:"mean"`
	Scale f32Ref `json:"scale"`
}

type rawFeatureBank struct {
	FeatureMean          f32Ref     `json:"feature_mean"`
	FeatureScale         f32Ref     `json:"feature_scale"`
	NuisanceBasis        []f32Ref   `json:"nuisance_basis"`
	Centroids            []f32Ref   `json:"centroids"`
	EnvironmentCentroids [][]f32Ref `json:"environment_centroids"`
}

type rawHeader struct {
	Schema                string           `json:"schema"`
	BaseSHA256            string           `json:"base_sha256"`
	SourceReferenceSHA256 string           `json:"source_reference_sha256"`
	BankBuiltAt           string           `json:"bank_built_at"`
	ModelIDs              []string         `json:"model_ids"`
	ResponseCounts        f32Ref           `json:"response_counts"`
	Calibration           *calibrationHead `json:"calibration"`
	Ranker                struct {
		HeadParams []rawMeanScale `json:"head_params"`
		FullParams []rawMeanScale `json:"full_params"`
		LDAWeights []f32Ref       `json:"lda_weights"`
		LDABias    f32Ref         `json:"lda_bias"`
		References [][]f32Ref     `json:"references"`
		Bank       struct {
			Hellinger     rawFeatureBank `json:"hellinger"`
			OrderedBlocks rawFeatureBank `json:"ordered_blocks"`
		} `json:"bank"`
		Blend struct {
			Frequency  float64 `json:"frequency"`
			Positional float64 `json:"positional"`
		} `json:"blend"`
		Positional struct {
			Params  []rawMeanScale `json:"params"`
			Weights []f32Ref       `json:"weights"`
			Bias    f32Ref         `json:"bias"`
		} `json:"positional"`
	} `json:"ranker"`
}

type floatTable struct {
	floats []float64
	err    error
}

func (t *floatTable) vec(r f32Ref) []float64 {
	if r.empty {
		return []float64{}
	}
	if r.offset+r.n > len(t.floats) {
		t.err = errors.New("float reference out of range")
		return nil
	}
	return t.floats[r.offset : r.offset+r.n : r.offset+r.n]
}

func (t *floatTable) mat(refs []f32Ref) [][]float64 {
	out := make([][]float64, len(refs))
	for i, r := range refs {
		out[i] = t.vec(r)
	}
	return out
}

func (t *floatTable) mats(refs [][]f32Ref) [][][]float64 {
	out := make([][][]float64, len(refs))
	for i, r := range refs {
		out[i] = t.mat(r)
	}
	return out
}

func (t *floatTable) params(raw []rawMeanScale) []meanScale {
	out := make([]meanScale, len(raw))
	for i, r := range raw {
		out[i] = meanScale{mean: t.vec(r.Mean), scale: t.vec(r.Scale)}
	}
	return out
}

func (t *floatTable) bank(raw *rawFeatureBank) featureBank {
	return featureBank{
		featureMean:          t.vec(raw.FeatureMean),
		featureScale:         t.vec(raw.FeatureScale),
		nuisanceBasis:        t.mat(raw.NuisanceBasis),
		centroids:            t.mat(raw.Centroids),
		environmentCentroids: t.mats(raw.EnvironmentCentroids),
	}
}

type detector struct {
	schema                string
	baseSHA256            string
	sourceReferenceSHA256 string
	bankBuiltAt           string
	modelIDs              []string
	responseCounts        []float64
	calibration           *calibrationHead

	headParams, fullParams []meanScale
	ldaWeights             [][]float64
	ldaBias                []float64
	references             [][][]float64
	referenceNorms         [][]float64
	hellinger              featureBank
	orderedBlocks          featureBank
	blendFrequency         float64
	blendPositional        float64
	positional             positionalHead
}

// Bank 解析后的多家族指纹检测库
type Bank struct {
	BuiltAt string
	Models  []BankModel

	det        *detector
	modelIndex map[string]int
	options    []ModelOption
}

const bankIdleUnloadTTL = 10 * time.Minute

var (
	modelsOnce    sync.Once
	cachedOptions []ModelOption
	modelsLoadErr error

	bankMu        sync.Mutex
	bankInst      *Bank
	bankIdleTimer *time.Timer
)

// explicitModelAliases 将常见上游 API 模型名映射到 Dubias 参考库中的规范模型 ID。
var explicitModelAliases = map[string]string{
	// GPT 6-astra 与 6.1-sol 数字指纹分布高度重合，Dubias 参考库将其合并为 gpt-6-astra（展示名 gpt-6-astra/6.1-sol）
	"gpt-6.1-sol": "gpt-6-astra",

	// Anthropic 官方 API 使用连字符版本号（如 claude-opus-5-5 / claude-haiku-4-5-20251001），Dubias 库内 ID 为点号（claude-opus-5.5）
	"claude-haiku-4-5-20251001": "claude-haiku-4.5",
	"claude-haiku-4-5":          "claude-haiku-4.5",
	"claude-sonnet-4-6":         "claude-sonnet-4.6",
	"claude-opus-4-6":           "claude-opus-4.6",
	"claude-opus-4-7":           "claude-opus-4.7",
	"claude-opus-4-8":           "claude-opus-4.8",
	"claude-opus-5-5":           "claude-opus-5.5",
	"claude-sonnet-5-5":         "claude-sonnet-5.5",
	"claude-haiku-5-5":          "claude-haiku-5.5",
	"claude-fable-5-1":          "claude-fable-5.1",
	"claude-fable-5-2":          "claude-fable-5.2",

	// DeepSeek 常见别名
	"deepseek-flash": "deepseek-v4.1-flash-1214",
}

// anthropicRequestIDs 将库内点号版 Claude ID 转为 Anthropic Messages API 标准请求 ID，避免直连 Anthropic 兼容上游报 404。
var anthropicRequestIDs = map[string]string{
	"claude-haiku-4.5":  "claude-haiku-4-5-20251001",
	"claude-sonnet-4.6": "claude-sonnet-4-6",
	"claude-opus-4.6":   "claude-opus-4-6",
	"claude-opus-4.7":   "claude-opus-4-7",
	"claude-opus-4.8":   "claude-opus-4-8",
	"claude-opus-5.5":   "claude-opus-5-5",
	"claude-sonnet-5.5": "claude-sonnet-5-5",
	"claude-haiku-5.5":  "claude-haiku-5-5",
	"claude-fable-5.1":  "claude-fable-5-1",
	"claude-fable-5.2":  "claude-fable-5-2",
}

var (
	reDateSuffix      = regexp.MustCompile(`-202\d{5}$`)
	reClaudeHyphenVer = regexp.MustCompile(`^(claude-[a-z]+-\d+)-(\d+)$`)
)

// SupportedModels 仅解析轻量级 models.json 元数据（~18 KiB），不解压 6.88 MiB 浮点检测器矩阵，
// 避免仅打开 Web 管理面板或查看模型列表时常驻占用 ~40 MiB 物理内存。
func SupportedModels() ([]ModelOption, error) {
	modelsOnce.Do(func() {
		var meta struct {
			Models []BankModel `json:"models"`
		}
		if err := json.Unmarshal(detectorModelsJSON, &meta); err != nil {
			modelsLoadErr = fmt.Errorf("解析模型元数据失败: %w", err)
			return
		}
		if len(meta.Models) == 0 {
			modelsLoadErr = errors.New("模型元数据为空")
			return
		}
		cachedOptions = buildSortedOptions(meta.Models)
	})
	if modelsLoadErr != nil {
		return nil, modelsLoadErr
	}
	out := make([]ModelOption, len(cachedOptions))
	copy(out, cachedOptions)
	return out, nil
}

// LoadBank 按需解压并解析内置的多家族指纹检测器，并在空闲 10 分钟后自动卸载权重矩阵回收物理内存。
func LoadBank() (*Bank, error) {
	bankMu.Lock()
	defer bankMu.Unlock()

	if bankInst != nil {
		resetBankIdleTimerLocked()
		return bankInst, nil
	}

	zr, err := gzip.NewReader(bytes.NewReader(detectorFileGZ))
	if err != nil {
		return nil, fmt.Errorf("解压指纹库失败: %w", err)
	}
	buf := bytes.NewBuffer(make([]byte, 0, 7*1024*1024))
	_, err = buf.ReadFrom(zr)
	_ = zr.Close()
	if err != nil {
		return nil, fmt.Errorf("读取指纹库失败: %w", err)
	}
	b, err := decodeBank(buf.Bytes(), detectorModelsJSON)
	if err != nil {
		return nil, err
	}
	bankInst = b
	resetBankIdleTimerLocked()
	return bankInst, nil
}

func resetBankIdleTimerLocked() {
	if bankIdleTimer != nil {
		bankIdleTimer.Stop()
	}
	bankIdleTimer = time.AfterFunc(bankIdleUnloadTTL, func() {
		bankMu.Lock()
		hadBank := bankInst != nil
		bankInst = nil
		bankIdleTimer = nil
		bankMu.Unlock()
		if hadBank {
			runtime.GC()
			debug.FreeOSMemory()
		}
	})
}

func decodeBank(data, modelsRaw []byte) (*Bank, error) {
	if len(data) < 4 {
		return nil, errors.New("指纹检测器缺少头部")
	}
	headerLength := uint64(binary.LittleEndian.Uint32(data[:4]))
	start := (4 + headerLength + 3) &^ 3
	if 4+headerLength > uint64(len(data)) || start > uint64(len(data)) || (uint64(len(data))-start)%4 != 0 {
		return nil, errors.New("指纹检测器二进制已损坏或截断")
	}
	planes := data[start:]
	count := len(planes) / 4
	floats := make([]float64, count)
	for i := range floats {
		bits := uint32(planes[i]) | uint32(planes[count+i])<<8 | uint32(planes[2*count+i])<<16 | uint32(planes[3*count+i])<<24
		floats[i] = float64(math.Float32frombits(bits))
	}

	var raw rawHeader
	if err := json.Unmarshal(data[4:4+headerLength], &raw); err != nil {
		return nil, fmt.Errorf("解析指纹检测器头部失败: %w", err)
	}
	if raw.Schema != "shared-detector-v2" {
		return nil, fmt.Errorf("不支持的指纹检测器 schema: %s", raw.Schema)
	}

	t := &floatTable{floats: floats}
	r := &raw.Ranker
	d := &detector{
		schema:                raw.Schema,
		baseSHA256:            raw.BaseSHA256,
		sourceReferenceSHA256: raw.SourceReferenceSHA256,
		bankBuiltAt:           raw.BankBuiltAt,
		modelIDs:              raw.ModelIDs,
		responseCounts:        t.vec(raw.ResponseCounts),
		calibration:           raw.Calibration,
		headParams:            t.params(r.HeadParams),
		fullParams:            t.params(r.FullParams),
		ldaWeights:            t.mat(r.LDAWeights),
		ldaBias:               t.vec(r.LDABias),
		references:            t.mats(r.References),
		hellinger:             t.bank(&r.Bank.Hellinger),
		orderedBlocks:         t.bank(&r.Bank.OrderedBlocks),
		blendFrequency:        r.Blend.Frequency,
		blendPositional:       r.Blend.Positional,
		positional: positionalHead{
			params:  t.params(r.Positional.Params),
			weights: t.mat(r.Positional.Weights),
			bias:    t.vec(r.Positional.Bias),
		},
	}
	if t.err != nil {
		return nil, fmt.Errorf("指纹检测器向量越界: %w", t.err)
	}

	var meta struct {
		BuiltAt string      `json:"built_at"`
		Models  []BankModel `json:"models"`
	}
	if err := json.Unmarshal(modelsRaw, &meta); err != nil {
		return nil, fmt.Errorf("解析模型元数据失败: %w", err)
	}
	if len(meta.Models) == 0 || len(meta.Models) != len(d.modelIDs) {
		return nil, fmt.Errorf("模型元数据数量 (%d) 与检测器 (%d) 不一致", len(meta.Models), len(d.modelIDs))
	}
	for i, m := range meta.Models {
		if m.ID != d.modelIDs[i] {
			return nil, fmt.Errorf("模型元数据顺序不匹配: %s != %s", m.ID, d.modelIDs[i])
		}
	}

	d.referenceNorms = make([][]float64, len(d.references))
	for m, rows := range d.references {
		norms := make([]float64, len(rows))
		for i, row := range rows {
			norms[i] = dot(row, row)
		}
		d.referenceNorms[m] = norms
	}

	index := make(map[string]int, len(meta.Models))
	for i, m := range meta.Models {
		index[strings.ToLower(m.ID)] = i
	}

	b := &Bank{
		BuiltAt:    meta.BuiltAt,
		Models:     meta.Models,
		det:        d,
		modelIndex: index,
	}
	b.options = buildSortedOptions(meta.Models)
	return b, nil
}

var familySortRank = map[string]int{
	"gpt":      1,
	"claude":   2,
	"gemini":   3,
	"deepseek": 4,
	"qwen":     5,
	"grok":     6,
	"glm":      7,
	"kimi":     8,
	"minimax":  9,
	"hunyuan":  10,
	"muse":     11,
	"mimo":     12,
	"seed":     13,
	"step":     14,
	"swe":      15,
	"ergo":     16,
}

func buildSortedOptions(models []BankModel) []ModelOption {
	opts := make([]ModelOption, 0, len(models)+1)
	for _, m := range models {
		reqID := m.ID
		display := m.DisplayName
		if display == "" {
			display = m.ID
		}
		if anthID, ok := anthropicRequestIDs[m.ID]; ok {
			reqID = anthID
		}
		if m.ID == "gpt-6-astra" {
			// 同时提供独立的 gpt-6-astra 与 gpt-6.1-sol 两个可点选芯片，便于直连上游按准确模型名发请求
			opts = append(opts,
				ModelOption{
					ID:          "gpt-6-astra",
					DisplayName: "gpt-6-astra",
					Family:      m.Family,
					FamilyName:  m.FamilyName,
				},
				ModelOption{
					ID:          "gpt-6.1-sol",
					DisplayName: "gpt-6.1-sol",
					Family:      m.Family,
					FamilyName:  m.FamilyName,
				},
			)
			continue
		}
		opts = append(opts, ModelOption{
			ID:          reqID,
			DisplayName: display,
			Family:      m.Family,
			FamilyName:  m.FamilyName,
		})
	}

	sort.SliceStable(opts, func(i, j int) bool {
		ri, okI := familySortRank[opts[i].Family]
		if !okI {
			ri = 99
		}
		rj, okJ := familySortRank[opts[j].Family]
		if !okJ {
			rj = 99
		}
		if ri != rj {
			return ri < rj
		}
		// 同一家族内较新的高版本排在前面
		return compareVersionDesc(opts[i].DisplayName, opts[j].DisplayName)
	})
	return opts
}

func compareVersionDesc(a, b string) bool {
	na := extractVersionNums(a)
	nb := extractVersionNums(b)
	maxLen := max(len(na), len(nb))
	for k := 0; k < maxLen; k++ {
		va, vb := 0, 0
		if k < len(na) {
			va = na[k]
		}
		if k < len(nb) {
			vb = nb[k]
		}
		if va != vb {
			return va > vb
		}
	}
	// GPT 同代内部按 astra > sol > terra > luna 排序
	ta, tb := gptTierRank(a), gptTierRank(b)
	if ta != tb {
		return ta < tb
	}
	return a < b
}

func extractVersionNums(s string) []int {
	var nums []int
	cur := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			if cur < 0 {
				cur = int(c - '0')
			} else {
				cur = cur*10 + int(c-'0')
			}
		} else if cur >= 0 {
			// 忽略 8 位日期后缀（如 20251001）避免干扰主版本号排序
			if cur < 20000000 {
				nums = append(nums, cur)
			}
			cur = -1
		}
	}
	if cur >= 0 && cur < 20000000 {
		nums = append(nums, cur)
	}
	return nums
}

func gptTierRank(s string) int {
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(lower, "astra") || strings.Contains(lower, "opus") || strings.Contains(lower, "pro"):
		return 1
	case strings.Contains(lower, "sol") || strings.Contains(lower, "sonnet"):
		return 2
	case strings.Contains(lower, "terra") || strings.Contains(lower, "flash"):
		return 3
	case strings.Contains(lower, "luna") || strings.Contains(lower, "haiku") || strings.Contains(lower, "lite"):
		return 4
	default:
		return 5
	}
}

// SupportedModels 返回前端选择器可用的模型列表。
func (b *Bank) SupportedModels() []ModelOption {
	if b == nil {
		return nil
	}
	return slices.Clone(b.options)
}

// CanonicalModelID 将用户输入或映射后的模型名解析为参考库内的规范模型 ID。
func (b *Bank) CanonicalModelID(model string) (string, bool) {
	if b == nil {
		return "", false
	}
	norm := strings.ToLower(strings.TrimSpace(model))
	if norm == "" {
		return "", false
	}
	// 去除可选的命名空间前缀（如 openai/gpt-6.3-astra、anthropic/claude-opus-5.5、models/gemini-2.5-pro）
	if slash := strings.LastIndexByte(norm, '/'); slash >= 0 {
		norm = norm[slash+1:]
	}
	if idx, ok := b.modelIndex[norm]; ok {
		return b.Models[idx].ID, true
	}
	if target, ok := explicitModelAliases[norm]; ok {
		if idx, exists := b.modelIndex[target]; exists {
			return b.Models[idx].ID, true
		}
	}
	// 去除末尾日期后缀后再试（例如 claude-sonnet-4-6-20260301 -> claude-sonnet-4-6 -> claude-sonnet-4.6）
	stripped := reDateSuffix.ReplaceAllString(norm, "")
	if stripped != norm {
		if idx, ok := b.modelIndex[stripped]; ok {
			return b.Models[idx].ID, true
		}
		if target, ok := explicitModelAliases[stripped]; ok {
			if idx, exists := b.modelIndex[target]; exists {
				return b.Models[idx].ID, true
			}
		}
	}
	if m := reClaudeHyphenVer.FindStringSubmatch(stripped); len(m) == 3 {
		dotted := m[1] + "." + m[2]
		if idx, ok := b.modelIndex[dotted]; ok {
			return b.Models[idx].ID, true
		}
	}
	return "", false
}

// ContainsModel 判断模型名（含支持的官方别名）是否在指纹库覆盖范围内。
func (b *Bank) ContainsModel(model string) bool {
	_, ok := b.CanonicalModelID(model)
	return ok
}

// MatchesModel 判断归因出的 top-1 库模型是否与期望模型一致（自动处理 gpt-6.1-sol <-> gpt-6-astra 及 Claude 连字符别名）。
func (b *Bank) MatchesModel(topBankID, expectedModel string) bool {
	if b == nil {
		return false
	}
	expectedCanonical, ok := b.CanonicalModelID(expectedModel)
	if !ok {
		return false
	}
	topCanonical, okTop := b.CanonicalModelID(topBankID)
	if !okTop {
		topCanonical = strings.TrimSpace(topBankID)
	}
	return strings.EqualFold(topCanonical, expectedCanonical)
}

// AlternateClaudeModelID 为 Claude 模型在连字符风格（claude-opus-5-5）与点号风格（claude-opus-5.5）之间提供互备重试名。
func AlternateClaudeModelID(model string) string {
	trimmed := strings.TrimSpace(model)
	lower := strings.ToLower(trimmed)
	if !strings.HasPrefix(lower, "claude-") {
		return ""
	}
	for dotted, hyphen := range anthropicRequestIDs {
		if strings.EqualFold(trimmed, hyphen) {
			if dotted == "claude-haiku-4.5" {
				return "claude-haiku-4.5"
			}
			return dotted
		}
		if strings.EqualFold(trimmed, dotted) {
			return hyphen
		}
	}
	if strings.EqualFold(trimmed, "claude-haiku-4-5") {
		return "claude-haiku-4.5"
	}
	return ""
}
