package services

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestProviderConcurrencyLimiter_FIFOAndDynamicLimit(t *testing.T) {
	limiter := NewProviderConcurrencyLimiter()
	p1 := Provider{
		Name:                   "my-codex",
		MaxConcurrency:         1,
		ConcurrencyOverflow:    ConcurrencyOverflowWait,
		ConcurrencyWaitSeconds: 2,
	}

	rel1, waited1, err := limiter.Acquire(context.Background(), "codex", p1)
	if err != nil || waited1 != 0 {
		t.Fatalf("first acquire failed: waited=%v err=%v", waited1, err)
	}
	if got := limiter.InFlight("codex", p1); got != 1 {
		t.Fatalf("InFlight = %d, want 1", got)
	}

	// Second request with failover should reject immediately without waiting
	pFailover := p1
	pFailover.ConcurrencyOverflow = ConcurrencyOverflowFailover
	if _, _, err := limiter.Acquire(context.Background(), "codex", pFailover); err == nil {
		t.Fatal("expected failover concurrency error, got nil")
	} else if cerr, ok := isProviderConcurrencyFailover(err); !ok || cerr.Limit != 1 {
		t.Fatalf("unexpected error: %v", err)
	}

	// Enqueue two FIFO waiters and verify order
	var orderMu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	wg.Add(2)

	ready1 := make(chan struct{})
	go func() {
		defer wg.Done()
		close(ready1)
		rel, _, err := limiter.Acquire(context.Background(), "codex", p1)
		if err != nil {
			t.Errorf("waiter 1 err: %v", err)
			return
		}
		orderMu.Lock()
		order = append(order, 1)
		orderMu.Unlock()
		time.Sleep(30 * time.Millisecond)
		rel()
	}()
	<-ready1
	time.Sleep(15 * time.Millisecond)

	ready2 := make(chan struct{})
	go func() {
		defer wg.Done()
		close(ready2)
		rel, _, err := limiter.Acquire(context.Background(), "codex", p1)
		if err != nil {
			t.Errorf("waiter 2 err: %v", err)
			return
		}
		orderMu.Lock()
		order = append(order, 2)
		orderMu.Unlock()
		rel()
	}()
	<-ready2
	time.Sleep(15 * time.Millisecond)

	// Release slot 1 -> waiter 1 runs -> waiter 2 runs
	rel1()
	wg.Wait()

	if len(order) != 2 || order[0] != 1 || order[1] != 2 {
		t.Fatalf("FIFO order violated: got %v, want [1 2]", order)
	}
	if got := limiter.InFlight("codex", p1); got != 0 {
		t.Fatalf("InFlight after all released = %d, want 0", got)
	}
}

func TestProviderConcurrencyLimiter_SharedGroupAndCancelSafety(t *testing.T) {
	limiter := NewProviderConcurrencyLimiter()
	codexProv := Provider{
		Name:                   "my-codex",
		MaxConcurrency:         1,
		ConcurrencyOverflow:    ConcurrencyOverflowWait,
		ConcurrencyWaitSeconds: 5,
		ConcurrencyGroup:       "CPA-Plus",
	}
	imageProv := Provider{
		Name:                "my-codex-image",
		MaxConcurrency:      1,
		ConcurrencyOverflow: ConcurrencyOverflowFailover,
		ConcurrencyGroup:    "cpa-plus", // case-insensitive shared group
	}

	rel, _, err := limiter.Acquire(context.Background(), "codex", codexProv)
	if err != nil {
		t.Fatalf("codex acquire failed: %v", err)
	}

	// Image provider in same group must see the occupied slot
	if _, _, err := limiter.Acquire(context.Background(), "gpt-image", imageProv); err == nil {
		t.Fatal("expected shared group saturation for image provider")
	}

	// Cancelled waiter must not leak slots
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, _, err := limiter.Acquire(ctx, "codex", codexProv); err == nil {
		t.Fatal("expected cancelled acquire error")
	}

	rel()
	if got := limiter.InFlight("codex", codexProv); got != 0 {
		t.Fatalf("InFlight after cancel + release = %d, want 0", got)
	}

	// Must still be acquirable afterwards
	rel2, _, err := limiter.Acquire(context.Background(), "gpt-image", imageProv)
	if err != nil {
		t.Fatalf("post-cancel acquire failed: %v", err)
	}
	rel2()
}

func TestRelayConcurrency_StreamingHoldWaitAndFailoverWithoutBlacklist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	isolatedHome := t.TempDir()
	t.Setenv("HOME", isolatedHome)
	t.Setenv("USERPROFILE", isolatedHome)

	// Primary upstream streams in two chunks gated by a channel so we prove the slot is held until stream EOF.
	primaryEntered := make(chan struct{}, 4)
	releaseStream := make(chan struct{})
	var primaryActive atomic.Int32
	var primaryMaxActive atomic.Int32

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := primaryActive.Add(1)
		for {
			prev := primaryMaxActive.Load()
			if cur <= prev || primaryMaxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer primaryActive.Add(-1)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"status\":\"in_progress\"}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		primaryEntered <- struct{}{}
		<-releaseStream
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":5,\"total_tokens\":10}}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer primarySrv.Close()

	var backupHits atomic.Int32
	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"resp_backup","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":2,"total_tokens":4}}`))
	}))
	defer backupSrv.Close()

	ps := NewProviderService()
	as := NewAppSettingsService(nil)
	bs := NewBlacklistService(NewSettingsService(), nil)

	// Case A: failover mode should immediately route 2nd concurrent request to backup WITHOUT blacklisting primary
	err := ps.SaveProviders("codex", []Provider{
		{
			ID:                  1,
			Name:                "primary-plus",
			APIURL:              primarySrv.URL,
			APIKey:              "sk-primary",
			Enabled:             true,
			Level:               1,
			MaxConcurrency:      1,
			ConcurrencyOverflow: ConcurrencyOverflowFailover,
		},
		{
			ID:      2,
			Name:    "backup-payg",
			APIURL:  backupSrv.URL,
			APIKey:  "sk-backup",
			Enabled: true,
			Level:   2,
		},
	})
	if err != nil {
		t.Fatalf("SaveProviders: %v", err)
	}

	relay := NewProviderRelayService(ps, nil, nil, bs, nil, as, ":0")
	router := gin.New()
	router.POST("/responses", relay.proxyHandler("codex", "/responses"))

	reqBody := []byte(`{"model":"gpt-5-codex","input":"hello","stream":true}`)
	firstDone := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		_, _ = io.ReadAll(rec.Body)
		firstDone <- rec.Code
	}()

	// Wait until primary stream is actively mid-flight (headers already flushed, body still streaming)
	select {
	case <-primaryEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for primarySrv entry")
	}

	// Fire 2nd concurrent request -> must fail over to backup immediately
	req2 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"second","stream":false}`)))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second request code = %d, body = %s", rec2.Code, rec2.Body.String())
	}
	if backupHits.Load() != 1 {
		t.Fatalf("backupHits = %d, want 1", backupHits.Load())
	}
	if blacklisted, _ := bs.IsBlacklisted("codex", "primary-plus"); blacklisted {
		t.Fatal("primary-plus must NOT be blacklisted on concurrency failover")
	}

	// Finish first stream
	close(releaseStream)
	if code := <-firstDone; code != http.StatusOK {
		t.Fatalf("first stream status = %d, want 200", code)
	}
	if primaryMaxActive.Load() > 1 {
		t.Fatalf("primary max concurrent in-flight = %d, want <= 1", primaryMaxActive.Load())
	}

	// Case B: wait mode timeout must return 429 directly and NOT touch backup-payg
	releaseStream = make(chan struct{})
	err = ps.SaveProviders("codex", []Provider{
		{
			ID:                     1,
			Name:                   "primary-plus",
			APIURL:                 primarySrv.URL,
			APIKey:                 "sk-primary",
			Enabled:                true,
			Level:                  1,
			MaxConcurrency:         1,
			ConcurrencyOverflow:    ConcurrencyOverflowWait,
			ConcurrencyWaitSeconds: 1,
		},
		{
			ID:      2,
			Name:    "backup-payg",
			APIURL:  backupSrv.URL,
			APIKey:  "sk-backup",
			Enabled: true,
			Level:   2,
		},
	})
	if err != nil {
		t.Fatalf("SaveProviders wait mode: %v", err)
	}

	firstDone2 := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		firstDone2 <- rec.Code
	}()
	select {
	case <-primaryEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for primarySrv entry")
	}

	backupBefore := backupHits.Load()
	req3 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"third","stream":false}`)))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	router.ServeHTTP(rec3, req3)

	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("wait timeout status = %d, want 429; body=%s", rec3.Code, rec3.Body.String())
	}
	if backupHits.Load() != backupBefore {
		t.Fatalf("wait mode must NOT fail over to backup, backupHits changed %d -> %d", backupBefore, backupHits.Load())
	}

	close(releaseStream)
	<-firstDone2

	// Case C: wait_failover mode waits briefly, then fails over to backup cleanly when primary stays busy
	releaseStream = make(chan struct{})
	err = ps.SaveProviders("codex", []Provider{
		{
			ID:                     1,
			Name:                   "primary-plus",
			APIURL:                 primarySrv.URL,
			APIKey:                 "sk-primary",
			Enabled:                true,
			Level:                  1,
			MaxConcurrency:         1,
			ConcurrencyOverflow:    ConcurrencyOverflowWaitFailover,
			ConcurrencyWaitSeconds: 1,
		},
		{
			ID:      2,
			Name:    "backup-payg",
			APIURL:  backupSrv.URL,
			APIKey:  "sk-backup",
			Enabled: true,
			Level:   2,
		},
	})
	if err != nil {
		t.Fatalf("SaveProviders wait_failover mode: %v", err)
	}

	firstDone3 := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		firstDone3 <- rec.Code
	}()
	select {
	case <-primaryEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for primarySrv entry")
	}

	backupBefore = backupHits.Load()
	startWaitFailover := time.Now()
	req4 := httptest.NewRequest(http.MethodPost, "/responses", bytes.NewReader([]byte(`{"model":"gpt-5-codex","input":"fourth","stream":false}`)))
	req4.Header.Set("Content-Type", "application/json")
	rec4 := httptest.NewRecorder()
	router.ServeHTTP(rec4, req4)
	elapsed := time.Since(startWaitFailover)

	if rec4.Code != http.StatusOK {
		t.Fatalf("wait_failover status = %d, want 200; body=%s", rec4.Code, rec4.Body.String())
	}
	if elapsed < 800*time.Millisecond {
		t.Fatalf("wait_failover did not wait before failing over: elapsed=%v", elapsed)
	}
	if backupHits.Load() != backupBefore+1 {
		t.Fatalf("wait_failover expected backup hit increment, got %d -> %d", backupBefore, backupHits.Load())
	}
	if blacklisted, _ := bs.IsBlacklisted("codex", "primary-plus"); blacklisted {
		t.Fatal("primary-plus must NOT be blacklisted on wait_failover")
	}

	close(releaseStream)
	<-firstDone3
}
