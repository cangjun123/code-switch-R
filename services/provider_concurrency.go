package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	ConcurrencyOverflowWait         = "wait"
	ConcurrencyOverflowWaitFailover = "wait_failover"
	ConcurrencyOverflowFailover     = "failover"

	DefaultConcurrencyWaitSeconds         = 60
	DefaultConcurrencyWaitFailoverSeconds = 15
)

// NormalizeConcurrencyOverflow 归一化渠道并发超限策略，默认采用 wait（纯排队等待，避免误切备用按量渠道）。
func NormalizeConcurrencyOverflow(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ConcurrencyOverflowWaitFailover:
		return ConcurrencyOverflowWaitFailover
	case ConcurrencyOverflowFailover:
		return ConcurrencyOverflowFailover
	default:
		return ConcurrencyOverflowWait
	}
}

// EffectiveConcurrencyWaitDuration 计算指定并发策略下的最长排队等待时长。
func EffectiveConcurrencyWaitDuration(overflow string, waitSeconds int) time.Duration {
	switch NormalizeConcurrencyOverflow(overflow) {
	case ConcurrencyOverflowFailover:
		return 0
	case ConcurrencyOverflowWaitFailover:
		if waitSeconds > 0 {
			return time.Duration(waitSeconds) * time.Second
		}
		return DefaultConcurrencyWaitFailoverSeconds * time.Second
	default:
		if waitSeconds > 0 {
			return time.Duration(waitSeconds) * time.Second
		}
		return DefaultConcurrencyWaitSeconds * time.Second
	}
}

// ProviderConcurrencyError 表示渠道因达到最大并发限制而未能获取执行槽位。
type ProviderConcurrencyError struct {
	ProviderName string
	BucketKey    string
	Limit        int
	Overflow     string
	Waited       time.Duration
	// ShouldAbort 为 true 时（wait 策略超时）直接向客户端返回 429，不切流到其他渠道。
	ShouldAbort bool
}

func (e *ProviderConcurrencyError) Error() string {
	if e == nil {
		return "provider reached max concurrency"
	}
	if e.Waited > 0 {
		return fmt.Sprintf("provider %q reached max concurrency (%d), queue wait timed out after %.1fs",
			e.ProviderName, e.Limit, e.Waited.Seconds())
	}
	return fmt.Sprintf("provider %q reached max concurrency (%d)", e.ProviderName, e.Limit)
}

func isProviderConcurrencyAbort(err error) (*ProviderConcurrencyError, bool) {
	var cerr *ProviderConcurrencyError
	if errors.As(err, &cerr) && cerr != nil && cerr.ShouldAbort {
		return cerr, true
	}
	return nil, false
}

func isProviderConcurrencyFailover(err error) (*ProviderConcurrencyError, bool) {
	var cerr *ProviderConcurrencyError
	if errors.As(err, &cerr) && cerr != nil && !cerr.ShouldAbort {
		return cerr, true
	}
	return nil, false
}

func shouldBypassProviderConcurrency(endpoint string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(endpoint))
	if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	trimmed = strings.TrimRight(trimmed, "/")
	return strings.HasSuffix(trimmed, "/count_tokens") || strings.HasSuffix(trimmed, "/input_tokens")
}

func normalizeConcurrencyPlatform(platform string) string {
	p := strings.ToLower(strings.TrimSpace(platform))
	switch p {
	case "claude-code", "claude_code":
		return "claude"
	case "gpt_image", "gptimage":
		return "gpt-image"
	default:
		return p
	}
}

func concurrencyBucketKey(platform string, provider Provider) string {
	if group := strings.TrimSpace(provider.ConcurrencyGroup); group != "" {
		return "group:" + strings.ToLower(group)
	}
	return "provider:" + normalizeConcurrencyPlatform(platform) + ":" + strings.ToLower(strings.TrimSpace(provider.Name))
}

type concurrencyWaiter struct {
	limit     int
	grantedCh chan struct{}
	granted   bool
	removed   bool
}

type concurrencyPool struct {
	mu       sync.Mutex
	inFlight int
	waiters  []*concurrencyWaiter
}

func (p *concurrencyPool) wakeEligibleLocked() {
	for len(p.waiters) > 0 {
		head := p.waiters[0]
		if head.removed {
			p.waiters[0] = nil
			p.waiters = p.waiters[1:]
			continue
		}
		if p.inFlight >= head.limit {
			break
		}
		p.waiters[0] = nil
		p.waiters = p.waiters[1:]
		head.removed = true
		head.granted = true
		p.inFlight++
		close(head.grantedCh)
	}
}

func (p *concurrencyPool) releaseLocked() {
	if p.inFlight > 0 {
		p.inFlight--
	}
	p.wakeEligibleLocked()
}

func (p *concurrencyPool) removeWaiterLocked(target *concurrencyWaiter) {
	if target == nil || target.removed {
		return
	}
	target.removed = true
	for i, w := range p.waiters {
		if w == target {
			copy(p.waiters[i:], p.waiters[i+1:])
			p.waiters[len(p.waiters)-1] = nil
			p.waiters = p.waiters[:len(p.waiters)-1]
			break
		}
	}
}

func (p *concurrencyPool) onceRelease() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			p.releaseLocked()
			p.mu.Unlock()
		})
	}
}

// ProviderConcurrencyLimiter 管理所有渠道/共享并发组的在飞请求信号量与 FIFO 排队。
type ProviderConcurrencyLimiter struct {
	mu    sync.Mutex
	pools map[string]*concurrencyPool
}

func NewProviderConcurrencyLimiter() *ProviderConcurrencyLimiter {
	return &ProviderConcurrencyLimiter{
		pools: make(map[string]*concurrencyPool),
	}
}

func (l *ProviderConcurrencyLimiter) getPool(key string) *concurrencyPool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if pool, ok := l.pools[key]; ok {
		return pool
	}
	pool := &concurrencyPool{}
	l.pools[key] = pool
	return pool
}

// InFlight 返回指定渠道（或其所属共享并发组）当前的在飞请求数。
func (l *ProviderConcurrencyLimiter) InFlight(platform string, provider Provider) int {
	if l == nil {
		return 0
	}
	key := concurrencyBucketKey(platform, provider)
	l.mu.Lock()
	pool, ok := l.pools[key]
	l.mu.Unlock()
	if !ok {
		return 0
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	return pool.inFlight
}

// Acquire 为一次上游请求申请并发槽位；返回的 release 必须在请求（含流式输出）彻底结束时调用。
func (l *ProviderConcurrencyLimiter) Acquire(ctx context.Context, platform string, provider Provider) (func(), time.Duration, error) {
	if l == nil || provider.MaxConcurrency <= 0 {
		return func() {}, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	limit := provider.MaxConcurrency
	overflow := NormalizeConcurrencyOverflow(provider.ConcurrencyOverflow)
	waitDur := EffectiveConcurrencyWaitDuration(overflow, provider.ConcurrencyWaitSeconds)
	bucketKey := concurrencyBucketKey(platform, provider)
	pool := l.getPool(bucketKey)

	pool.mu.Lock()
	pool.wakeEligibleLocked()
	if pool.inFlight < limit && len(pool.waiters) == 0 {
		pool.inFlight++
		pool.mu.Unlock()
		return pool.onceRelease(), 0, nil
	}

	if ctx.Err() != nil {
		pool.mu.Unlock()
		return nil, 0, errClientAbort
	}

	if waitDur <= 0 {
		pool.mu.Unlock()
		return nil, 0, &ProviderConcurrencyError{
			ProviderName: provider.Name,
			BucketKey:    bucketKey,
			Limit:        limit,
			Overflow:     overflow,
			Waited:       0,
			ShouldAbort:  false,
		}
	}

	waiter := &concurrencyWaiter{
		limit:     limit,
		grantedCh: make(chan struct{}),
	}
	pool.waiters = append(pool.waiters, waiter)
	queuedCount := len(pool.waiters)
	inFlightNow := pool.inFlight
	pool.mu.Unlock()

	fmt.Printf("[Concurrency] ⏳ Provider %s (%s) 在飞 %d/%d，进入排队 #%d（策略=%s, 最长等待=%s）\n",
		provider.Name, bucketKey, inFlightNow, limit, queuedCount, overflow, waitDur)

	waitStart := time.Now()
	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case <-waiter.grantedCh:
		waited := time.Since(waitStart)
		fmt.Printf("[Concurrency] ▶️ Provider %s (%s) 排队 %.2fs 后取得槽位\n",
			provider.Name, bucketKey, waited.Seconds())
		return pool.onceRelease(), waited, nil

	case <-ctx.Done():
		pool.mu.Lock()
		if waiter.granted {
			pool.releaseLocked()
			pool.mu.Unlock()
		} else {
			pool.removeWaiterLocked(waiter)
			pool.mu.Unlock()
		}
		return nil, time.Since(waitStart), errClientAbort

	case <-timer.C:
		pool.mu.Lock()
		if waiter.granted {
			pool.mu.Unlock()
			waited := time.Since(waitStart)
			return pool.onceRelease(), waited, nil
		}
		pool.removeWaiterLocked(waiter)
		pool.mu.Unlock()
		waited := time.Since(waitStart)
		return nil, waited, &ProviderConcurrencyError{
			ProviderName: provider.Name,
			BucketKey:    bucketKey,
			Limit:        limit,
			Overflow:     overflow,
			Waited:       waited,
			ShouldAbort:  overflow == ConcurrencyOverflowWait,
		}
	}
}

func (prs *ProviderRelayService) getConcurrencyLimiter() *ProviderConcurrencyLimiter {
	if prs == nil {
		return nil
	}
	if limiter := prs.concurrencyLimiter.Load(); limiter != nil {
		return limiter
	}
	created := NewProviderConcurrencyLimiter()
	if prs.concurrencyLimiter.CompareAndSwap(nil, created) {
		return created
	}
	return prs.concurrencyLimiter.Load()
}

var cpaConcurrencyReleaseHold = 180 * time.Millisecond

func (prs *ProviderRelayService) forwardRequestWithConcurrency(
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
	if provider.MaxConcurrency > 0 && !shouldBypassProviderConcurrency(endpoint) {
		release, _, err := prs.getConcurrencyLimiter().Acquire(c.Request.Context(), kind, provider)
		if err != nil {
			return false, err
		}
		if isCLIProxyAPIProvider(provider, provider.APIURL) && cpaConcurrencyReleaseHold > 0 {
			defer func() {
				time.AfterFunc(cpaConcurrencyReleaseHold, release)
			}()
		} else {
			defer release()
		}
	}
	return prs.forwardRequest(c, kind, provider, endpoint, query, clientHeaders, bodyBytes, isStream, model)
}

func (prs *ProviderRelayService) forwardOpenAIImageRequestWithConcurrency(
	c *gin.Context,
	kind string,
	provider Provider,
	endpoint string,
	query map[string]string,
	clientHeaders map[string]string,
	body []byte,
	effectiveModel string,
	streamRequested bool,
	asyncMode bool,
) (bool, error) {
	if provider.MaxConcurrency > 0 {
		release, _, err := prs.getConcurrencyLimiter().Acquire(c.Request.Context(), kind, provider)
		if err != nil {
			return false, err
		}
		defer release()
	}
	return prs.forwardOpenAIImageRequest(c, kind, provider, endpoint, query, clientHeaders, body, effectiveModel, streamRequested, asyncMode)
}

func writeProviderConcurrencyExceeded(c *gin.Context, kind string, cerr *ProviderConcurrencyError) {
	msg := "provider reached max concurrency"
	if cerr != nil {
		msg = cerr.Error()
	}
	c.Header("Retry-After", "5")
	if strings.EqualFold(kind, ProviderKindGemini) {
		writeGeminiError(c, http.StatusTooManyRequests, msg)
		return
	}
	c.JSON(http.StatusTooManyRequests, gin.H{
		"type": "error",
		"error": gin.H{
			"type":    "rate_limit_error",
			"code":    "provider_concurrency_exceeded",
			"message": msg,
		},
		"message": msg,
	})
}
