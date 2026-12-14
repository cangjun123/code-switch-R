package modeltrace

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
)

//go:embed templates.json
var templatesJSON []byte

// Challenge 单条随机整数生成挑战
type Challenge struct {
	ID            string `json:"id"`
	Prompt        string `json:"prompt"`
	ExpectedCount int    `json:"expectedCount"`
}

type challengeLanguage struct {
	ID         string   `json:"id"`
	Space      string   `json:"space"`
	Openings   []string `json:"openings"`
	Actions    []string `json:"actions"`
	Request    string   `json:"request"`
	Rules      string   `json:"rules"`
	Endings    []string `json:"endings"`
	Separators []string `json:"separators"`
	Start      string   `json:"start"`
}

var challengeLanguages = func() []challengeLanguage {
	var parsed struct {
		Languages []challengeLanguage `json:"languages"`
	}
	if err := json.Unmarshal(templatesJSON, &parsed); err != nil || len(parsed.Languages) == 0 {
		panic("modeltrace: invalid embedded templates.json")
	}
	return parsed.Languages
}()

func randomIndex(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic("modeltrace: crypto/rand failed: " + err.Error())
	}
	return int(v.Int64())
}

func choose[T any](values []T) T {
	return values[randomIndex(len(values))]
}

// NewSessionToken 生成短随机十六进制会话令牌。
func NewSessionToken() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b[:])
}

func uuidV4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return NewSessionToken()
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// GenerateChallenges 生成 count 条多语言动态随机整数挑战（目标长度分布在 292..332，避免固定提示词被中转站缓存作弊）。
func GenerateChallenges(count int) []Challenge {
	if count <= 0 {
		count = 1
	}
	available := make([]int, 41)
	for i := range available {
		available[i] = 292 + i
	}
	if count > len(available) {
		count = len(available)
	}
	challenges := make([]Challenge, count)
	for index := range challenges {
		k := randomIndex(len(available))
		length := available[k]
		available = append(available[:k], available[k+1:]...)

		lang := choose(challengeLanguages)
		reqText := strings.Replace(lang.Request, "{action}", choose(lang.Actions), 1)
		reqText = strings.Replace(reqText, "{count}", strconv.Itoa(length), 1)
		challenges[index] = Challenge{
			ID:            "probe-" + strconv.Itoa(index+1) + "-" + uuidV4(),
			ExpectedCount: length,
			Prompt: strings.Join([]string{
				choose(lang.Openings),
				reqText,
				lang.Rules,
				choose(lang.Endings),
				choose(lang.Separators),
				lang.Start,
			}, lang.Space),
		}
	}
	return challenges
}
