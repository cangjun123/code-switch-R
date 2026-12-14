package modeltrace

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Output 单轮待评分的模型回答
type Output struct {
	Text          string `json:"text"`
	ExpectedCount int    `json:"expected_count"`
}

// CandidateResult 单个候选模型的归因得分与校准概率
type CandidateResult struct {
	Model             string  `json:"model"`
	DisplayName       string  `json:"display_name"`
	Family            string  `json:"family"`
	FamilyName        string  `json:"family_name"`
	Probability       float64 `json:"probability"`
	ProfileSimilarity float64 `json:"profile_similarity"`
	Score             float64 `json:"score"`
}

// SequenceShape 连续数字形态指标（用于识别程序生成的伪随机数或排序数列）
type SequenceShape struct {
	Autocorrelation float64 `json:"autocorrelation"`
	SmallStepShare  float64 `json:"small_step_share"`
	ModelLike       bool    `json:"model_like"`
}

// Analysis 完整归因输出
type Analysis struct {
	Decision         string            `json:"decision"`
	TopModel         string            `json:"top_model"`
	PredictionName   string            `json:"prediction_name"`
	FamilyPrediction string            `json:"family_prediction"`
	Probability      float64           `json:"probability"`
	Calibrated       bool              `json:"calibrated"`
	UsedOutputs      int               `json:"used_outputs"`
	ValidNumberCount int               `json:"valid_number_count"`
	Sequence         *SequenceShape    `json:"sequence,omitempty"`
	Results          []CandidateResult `json:"results"`
}

var (
	ErrInsufficientValidNumbers = errors.New("回答中 1~355 范围内的有效数字不足")
	ErrNotModelSequence         = errors.New("数字序列分布不符合大语言模型特征（疑似程序生成或已排序序列）")
)

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func numberValue(digits string) (int, bool) {
	digits = strings.TrimLeft(digits, "0")
	if digits == "" || len(digits) > 3 {
		return 0, false
	}
	v, _ := strconv.Atoi(digits)
	return v, v >= ValueMin && v <= ValueMax
}

func hasLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// ParseNumbers 提取文本中最长的一段连续 1..355 整数序列；中间出现字母/汉字即切分段落（天然隔离思考过程的自然语言干扰）。
func ParseNumbers(text string) []int {
	var best, current []int
	previousEnd := 0
	for i := 0; i < len(text); {
		if !isDigit(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isDigit(text[i]) {
			i++
		}
		if len(current) > 0 && hasLetter(text[previousEnd:start]) {
			if len(current) > len(best) {
				best = current
			}
			current = nil
		}
		if v, ok := numberValue(text[start:i]); ok {
			current = append(current, v)
		}
		previousEnd = i
	}
	if len(current) > len(best) {
		best = current
	}
	if best == nil {
		return []int{}
	}
	return best
}

// MinimumAcceptedNumbers 按期望长度计算最少需要解析出的有效整数个数。
func MinimumAcceptedNumbers(expected int) int {
	if expected <= 0 {
		return MinimumValidNumbers
	}
	return max(MinimumValidNumbers, int(math.Ceil(float64(expected)*0.55)))
}

func requestedNumbers(numbers []int, expected int) []int {
	if expected > 0 && len(numbers) > expected {
		return numbers[:expected]
	}
	return numbers
}

// PrepareOutput 校验单轮输出是否达到最少有效整数要求。
func PrepareOutput(out Output) (numbers []int, minimum int, ok bool) {
	parsed := ParseNumbers(out.Text)
	minimum = MinimumAcceptedNumbers(out.ExpectedCount)
	ok = len(parsed) >= minimum
	numbers = requestedNumbers(parsed, out.ExpectedCount)
	return numbers, minimum, ok
}

// Analyze 对 1~3 轮输出执行 shared-detector-v2 多视图指纹归因。
// 当拥有 3 轮有效输出时使用参考库绑定的精确温度校准概率；不足 3 轮时按样本数做平方根温度缩放以供界面展示相对置信度。
func Analyze(outputs []Output, _ string, bank *Bank) (*Analysis, error) {
	if bank == nil || bank.det == nil {
		var err error
		bank, err = LoadBank()
		if err != nil {
			return nil, err
		}
	}
	if len(outputs) == 0 {
		return nil, ErrInsufficientValidNumbers
	}

	var accepted [][]int
	totalValid := 0
	lastParsed, lastMin := 0, MinimumValidNumbers
	for _, out := range outputs {
		parsed := ParseNumbers(out.Text)
		minReq := MinimumAcceptedNumbers(out.ExpectedCount)
		lastParsed, lastMin = len(parsed), minReq
		if len(parsed) >= minReq {
			clipped := requestedNumbers(parsed, out.ExpectedCount)
			accepted = append(accepted, clipped)
			totalValid += len(clipped)
		}
	}

	used := len(accepted)
	if used == 0 {
		return nil, fmt.Errorf("%w（仅解析出 %d 个，至少需 %d 个）", ErrInsufficientValidNumbers, lastParsed, lastMin)
	}

	seq := computeSequenceShape(accepted)
	if !seq.ModelLike {
		return &Analysis{
			Decision:         "not_model",
			UsedOutputs:      used,
			ValidNumberCount: totalValid,
			Sequence:         seq,
		}, ErrNotModelSequence
	}

	det := bank.det
	ranking, err := det.rankNumbers(accepted)
	if err != nil {
		return nil, err
	}

	decision := "partial"
	calibrated := false
	var probs []float64
	if used >= RecommendedQueries {
		decision = "scored"
		probs = det.calibrate(ranking, 1.0)
		calibrated = probs != nil
	}
	if probs == nil {
		scale := math.Sqrt(float64(used) / float64(RecommendedQueries))
		probs = det.calibrate(ranking, scale)
	}
	if probs == nil {
		probs = softmaxWithTau(ranking, 2.0)
	}

	order := make([]int, len(det.modelIDs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		return ranking[order[a]] > ranking[order[b]]
	})

	minScore, maxScore := ranking[order[len(order)-1]], ranking[order[0]]
	scoreSpan := math.Max(maxScore-minScore, 1e-9)

	results := make([]CandidateResult, len(order))
	for k, idx := range order {
		m := bank.Models[idx]
		display := m.DisplayName
		if display == "" {
			display = m.ID
		}
		results[k] = CandidateResult{
			Model:             m.ID,
			DisplayName:       display,
			Family:            m.Family,
			FamilyName:        m.FamilyName,
			Probability:       probs[idx],
			ProfileSimilarity: (ranking[idx] - minScore) / scoreSpan,
			Score:             ranking[idx],
		}
	}

	top := results[0]
	return &Analysis{
		Decision:         decision,
		TopModel:         top.Model,
		PredictionName:   top.DisplayName,
		FamilyPrediction: top.FamilyName,
		Probability:      top.Probability,
		Calibrated:       calibrated,
		UsedOutputs:      used,
		ValidNumberCount: totalValid,
		Sequence:         seq,
		Results:          results,
	}, nil
}

// ==================== shared-detector-v2 特征提取与打分核心 ====================

func countNumbers(numbers []int) []float64 {
	counts := make([]float64, Dimension)
	for _, n := range numbers {
		counts[n-ValueMin]++
	}
	return counts
}

func hellingerFeature(counts []float64) []float64 {
	total := 0.0
	for _, v := range counts {
		total += v
	}
	total += Alpha * Dimension
	out := make([]float64, len(counts))
	for i, v := range counts {
		out[i] = math.Sqrt((v + Alpha) / total)
	}
	return out
}

func splitIntoFour(values []int) [4][]int {
	base, remainder := len(values)/4, len(values)%4
	var chunks [4][]int
	start := 0
	for i := range 4 {
		size := base
		if i < remainder {
			size++
		}
		chunks[i] = values[start : start+size]
		start += size
	}
	return chunks
}

func appendSqrtShares(out, bins []float64) []float64 {
	total := 0.0
	for _, v := range bins {
		total += v
	}
	for _, v := range bins {
		out = append(out, math.Sqrt(v/total))
	}
	return out
}

func orderedBlockFeature(numbers []int) []float64 {
	out := make([]float64, 0, 4*16+10)
	var bins [16]float64
	for _, chunk := range splitIntoFour(numbers) {
		for i := range bins {
			bins[i] = 0.5
		}
		for _, v := range chunk {
			bins[min(15, int(math.Floor(float64(v-1)/355*16)))]++
		}
		out = appendSqrtShares(out, bins[:])
	}
	var last [10]float64
	for i := range last {
		last[i] = 0.5
	}
	for _, v := range numbers {
		last[v%10]++
	}
	return appendSqrtShares(out, last[:])
}

var positionalWeights = [4]float64{0.6, 0.15, 0.125, 0.125}

var positionalScales = [4]float64{
	math.Sqrt(positionalWeights[0]),
	math.Sqrt(positionalWeights[1]),
	math.Sqrt(positionalWeights[2]),
	math.Sqrt(positionalWeights[3]),
}

var rbfCentres = func() [24]float64 {
	var c [24]float64
	for i := range c {
		c[i] = 1 + float64(i)*354/23
	}
	return c
}()

var sequenceLags = [...]int{1, 2, 3, 5, 8, 13, 21, 34}

func fraction(length int, test func(int) bool) float64 {
	hits := 0
	for i := range length {
		if test(i) {
			hits++
		}
	}
	return float64(hits) / float64(length)
}

func positionKernel(x []int) []float64 {
	n := float64(len(x))
	out := make([]float64, 34*3)
	var features [34]float64
	for position, value := range x {
		t := (float64(position)+0.5)*2/n - 1
		basis := [3]float64{t, 0.5 * (float64(3*t*t) - 1), 0.5 * (float64(5*math.Pow(t, 3)) - float64(3*t))}
		v := float64(value)
		for k, centre := range rbfCentres {
			d := (v - centre) / 20
			features[k] = math.Exp(-0.5 * (d * d))
		}
		for digit := range 10 {
			features[24+digit] = 0
			if digit == value%10 {
				features[24+digit] = 1
			}
		}
		for k, weight := range features {
			for j, b := range basis {
				out[k*3+j] += weight * b / n
			}
		}
	}
	return out
}

func centredTransitions(symbols []int, bins int) []float64 {
	joint := make([]float64, bins*bins)
	for i := range joint {
		joint[i] = 0.5
	}
	for i := 1; i < len(symbols); i++ {
		joint[symbols[i-1]*bins+symbols[i]]++
	}
	total := float64(len(symbols)-1) + 0.5*float64(bins*bins)
	for i := range joint {
		joint[i] /= total
	}
	rows, cols := make([]float64, bins), make([]float64, bins)
	for i, v := range joint {
		rows[i/bins] += v
	}
	for b := range cols {
		for a := range bins {
			cols[b] += joint[a*bins+b]
		}
	}
	for i := range joint {
		joint[i] -= rows[i/bins] * cols[i%bins]
	}
	return joint
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func signInt(x int) int {
	switch {
	case x > 0:
		return 1
	case x < 0:
		return -1
	default:
		return 0
	}
}

func sequenceFeatures(numbers []int) []float64 {
	n := len(numbers)
	x := make([]float64, n)
	for i, v := range numbers {
		x[i] = float64(v)
	}
	m, variance := meanVariance(x)
	sd := math.Max(math.Sqrt(variance), 1)
	s := make([]float64, n)
	for i, v := range x {
		s[i] = (v - m) / sd
	}

	out := make([]float64, 0, len(sequenceLags)*6+8*8+10*10+8)
	for _, lag := range sequenceLags {
		count := n - lag
		corr, dist := 0.0, 0.0
		for i := range count {
			corr += s[i+lag] * s[i]
			dist += math.Abs(float64(numbers[i+lag] - numbers[i]))
		}
		out = append(out,
			corr/float64(count),
			dist/float64(count)/ValueMax,
			fraction(count, func(i int) bool { return numbers[i+lag]-numbers[i] > 0 }),
			fraction(count, func(i int) bool { return numbers[i+lag]-numbers[i] == 0 }),
			fraction(count, func(i int) bool { return absInt(numbers[i+lag]-numbers[i]) <= 5 }),
			fraction(count, func(i int) bool { return absInt(numbers[i+lag]-numbers[i]) <= 20 }),
		)
	}

	bins, digits := make([]int, n), make([]int, n)
	for i, v := range numbers {
		bins[i] = min(7, (v-1)*8/ValueMax)
		digits[i] = v % 10
	}
	out = append(out, centredTransitions(bins, 8)...)
	out = append(out, centredTransitions(digits, 10)...)

	out = append(out,
		fraction(n-2, func(i int) bool {
			return signInt(numbers[i+2]-numbers[i+1]) == signInt(numbers[i+1]-numbers[i])
		}),
		fraction(n-2, func(i int) bool {
			return (numbers[i+2] - numbers[i+1]) == (numbers[i+1] - numbers[i])
		}),
		fraction(n-1, func(i int) bool { return numbers[i]%10 == numbers[i+1]%10 }),
		fraction(n-1, func(i int) bool { return math.Abs(s[i+1]-s[i]) > 1 }),
		fraction(n-1, func(i int) bool { return math.Abs(s[i+1]-s[i]) > 2 }),
	)

	for _, width := range []int{4, 8, 16} {
		cov := 0.0
		for i := 0; i+width <= n; i++ {
			var seen [16]bool
			unique := 0
			for _, v := range numbers[i : i+width] {
				b := min(15, (v-1)*16/ValueMax)
				if !seen[b] {
					seen[b] = true
					unique++
				}
			}
			cov += float64(unique) / float64(width)
		}
		out = append(out, cov/float64(n-width+1))
	}
	return out
}

func dot(a, b []float64) float64 {
	sum := 0.0
	for i, v := range a {
		sum += v * b[i]
	}
	return sum
}

func mean(a []float64) float64 {
	sum := 0.0
	for _, v := range a {
		sum += v
	}
	return sum / float64(len(a))
}

func meanVariance(a []float64) (float64, float64) {
	m := mean(a)
	v := 0.0
	for _, x := range a {
		d := x - m
		v += d * d
	}
	return m, v / float64(len(a))
}

func unitVector(a []float64) []float64 {
	scale := math.Max(math.Sqrt(dot(a, a)), 1e-12)
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = v / scale
	}
	return out
}

func standardize(v, center, scale []float64) []float64 {
	out := make([]float64, len(v))
	for i := range v {
		out[i] = (v[i] - center[i]) / scale[i]
	}
	return out
}

func subtractBasis(v []float64, basis [][]float64) []float64 {
	proj := make([]float64, len(v))
	for _, row := range basis {
		coef := dot(v, row)
		for i, val := range row {
			proj[i] += coef * val
		}
	}
	out := make([]float64, len(v))
	for i, x := range v {
		out[i] = x - proj[i]
	}
	return out
}

func zscore(a []float64) []float64 {
	m, variance := meanVariance(a)
	scale := math.Max(math.Sqrt(variance), 1e-12)
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = (v - m) / scale
	}
	return out
}

func columnMean(rows [][]float64) []float64 {
	out := make([]float64, len(rows[0]))
	for i := range out {
		for _, row := range rows {
			out[i] += row[i]
		}
		out[i] /= float64(len(rows))
	}
	return out
}

func median(a []float64) float64 {
	cp := slices.Clone(a)
	slices.Sort(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2
}

func joinBlocks(blocks [][]float64, params []meanScale, shares []float64) []float64 {
	totalLen := 0
	for _, b := range blocks {
		totalLen += len(b)
	}
	out := make([]float64, 0, totalLen)
	for j, block := range blocks {
		weight := math.Sqrt(shares[j])
		for _, v := range unitVector(standardize(block, params[j].mean, params[j].scale)) {
			out = append(out, v*weight)
		}
	}
	return out
}

func nearestSeven(x []float64, references [][]float64, norms []float64, scratch []float64) float64 {
	xx := dot(x, x)
	for i, row := range references {
		scratch[i] = math.Max(0, xx+norms[i]-2*dot(x, row))
	}
	slices.Sort(scratch)
	k := min(7, len(scratch))
	return mean(scratch[:k])
}

func (d *detector) baselineDecision(hellinger, ordered []float64) []float64 {
	h, o := &d.hellinger, &d.orderedBlocks
	hUnit := unitVector(subtractBasis(standardize(hellinger, h.featureMean, h.featureScale), h.nuisanceBasis))
	marginal := make([]float64, len(h.centroids))
	for i, row := range h.centroids {
		marginal[i] = dot(hUnit, row)
	}

	centered := standardize(ordered, o.featureMean, o.featureScale)
	rawUnit := unitVector(centered)
	projUnit := unitVector(subtractBasis(centered, o.nuisanceBasis))
	templates := make([]float64, len(o.centroids))
	nuisance := make([]float64, len(o.centroids))
	for i, row := range o.centroids {
		best := math.Inf(-1)
		for _, env := range o.environmentCentroids {
			best = math.Max(best, dot(rawUnit, env[i]))
		}
		templates[i] = best
		nuisance[i] = dot(projUnit, row)
	}
	tz, nz := zscore(templates), zscore(nuisance)
	for i := range tz {
		tz[i] = 0.5*tz[i] + 0.5*nz[i]
	}
	oz, mz := zscore(tz), zscore(marginal)
	for i := range mz {
		mz[i] = 0.5*mz[i] + 0.5*oz[i]
	}
	return mz
}

func positionalDecision(numbers []int, hellinger, ordered []float64, p *positionalHead) []float64 {
	blocks := [4][]float64{
		hellinger,
		ordered,
		positionKernel(numbers),
		sequenceFeatures(numbers),
	}
	totalLen := 0
	for _, b := range blocks {
		totalLen += len(b)
	}
	x := make([]float64, 0, totalLen)
	for j, block := range blocks {
		scale := positionalScales[j]
		for _, v := range unitVector(standardize(block, p.params[j].mean, p.params[j].scale)) {
			x = append(x, v*scale)
		}
	}
	scores := make([]float64, len(p.weights))
	for k, row := range p.weights {
		scores[k] = p.bias[k] + dot(row, x)
	}
	return scores
}

func (d *detector) rankNumbers(answers [][]int) ([]float64, error) {
	lda := make([][]float64, len(answers))
	baselines := make([][]float64, len(answers))
	positional := make([][]float64, len(answers))
	full := make([][]float64, len(answers))

	shares2 := []float64{0.75, 0.25}
	for k, n := range answers {
		h := hellingerFeature(countNumbers(n))
		o := orderedBlockFeature(n)
		full[k] = joinBlocks([][]float64{h, o}, d.fullParams, shares2)

		head := n[:min(128, len(n))]
		hx := joinBlocks([][]float64{hellingerFeature(countNumbers(head)), orderedBlockFeature(head)}, d.headParams, shares2)
		scores := make([]float64, len(d.ldaWeights))
		for i, row := range d.ldaWeights {
			scores[i] = dot(row, hx) + d.ldaBias[i]
		}
		lda[k] = zscore(scores)
		baselines[k] = d.baselineDecision(h, o)
		positional[k] = zscore(positionalDecision(n, h, o, &d.positional))
	}

	l := zscore(columnMean(lda))
	near := make([]float64, len(d.references))
	distances := make([]float64, len(full))
	var scratch []float64
	for m, ref := range d.references {
		scratch = slices.Grow(scratch[:0], len(ref))[:len(ref)]
		for k, x := range full {
			distances[k] = -nearestSeven(x, ref, d.referenceNorms[m], scratch)
		}
		near[m] = median(distances)
	}
	near = zscore(near)
	base := zscore(columnMean(baselines))

	frequency := make([]float64, len(l))
	for i, x := range l {
		frequency[i] = 0.5*x + 0.25*near[i] + 0.25*base[i]
	}
	frequency = zscore(frequency)
	pos := zscore(columnMean(positional))

	ranking := make([]float64, len(frequency))
	for i, x := range frequency {
		ranking[i] = d.blendFrequency*x + d.blendPositional*pos[i]
		if math.IsNaN(ranking[i]) || math.IsInf(ranking[i], 0) {
			return nil, errors.New("指纹计算出现非有限数值")
		}
	}
	return ranking, nil
}

func (d *detector) calibrate(ranking []float64, tauScale float64) []float64 {
	head := d.calibration
	if head == nil || head.Binding == nil {
		return nil
	}
	b := head.Binding
	if head.Schema != "shared-confidence-v2" || head.Method != "ranking-temperature" ||
		math.IsNaN(head.Tau) || head.Tau < 0.001 || head.Tau > 1000 ||
		b.BaseSHA256 != d.baseSHA256 || b.ReferenceSHA256 != d.sourceReferenceSHA256 ||
		len(b.ModelIDs) != len(ranking) || len(ranking) != len(d.modelIDs) || !slices.Equal(b.ModelIDs, d.modelIDs) {
		return nil
	}
	if tauScale <= 0 {
		tauScale = 1.0
	}
	return softmaxWithTau(ranking, head.Tau*tauScale)
}

func softmaxWithTau(ranking []float64, tau float64) []float64 {
	logits := make([]float64, len(ranking))
	maximum := math.Inf(-1)
	for i, score := range ranking {
		logits[i] = tau * score
		maximum = math.Max(maximum, logits[i])
	}
	sum := 0.0
	for i, v := range logits {
		logits[i] = math.Exp(v - maximum)
		sum += logits[i]
	}
	for i := range logits {
		logits[i] /= sum
	}
	return logits
}

func computeSequenceShape(answers [][]int) *SequenceShape {
	autocorrelations := make([]float64, len(answers))
	smallSteps := make([]float64, len(answers))
	nearbyPairs := make([]float64, len(answers))

	for k, n := range answers {
		closeAll, pairsAll := 0, 0
		for lag := 1; lag <= 3; lag++ {
			for i := lag; i < len(n); i++ {
				if absInt(n[i]-n[i-lag]) <= 20 {
					closeAll++
				}
				pairsAll++
			}
		}
		nearbyPairs[k] = float64(closeAll) / float64(pairsAll)

		values := make([]float64, len(n))
		for i, v := range n {
			values[i] = float64(v)
		}
		m, variance := meanVariance(values)
		steps := len(n) - 1
		cov, small := 0.0, 0.0
		for i := range steps {
			cov += (values[i+1] - m) * (values[i] - m)
			if absInt(n[i+1]-n[i]) <= 20 {
				small++
			}
		}
		autocorrelations[k] = 1
		if variance != 0 {
			autocorrelations[k] = cov / float64(steps) / variance
		}
		smallSteps[k] = small / float64(steps)
	}

	a, s := median(autocorrelations), median(smallSteps)
	return &SequenceShape{
		Autocorrelation: a,
		SmallStepShare:  s,
		ModelLike:       a <= -0.23 || s <= 0.05 || median(nearbyPairs) <= 0.07,
	}
}
