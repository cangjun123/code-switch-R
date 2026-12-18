package services

import (
	"bytes"
	"context"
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

	"github.com/daodao97/xgo/xrequest"
	"github.com/gin-gonic/gin"
)

func useCodexPreflightTimeout(t *testing.T, timeout time.Duration) {
	t.Helper()
	previous := codexResponsePreflightTimeout
	codexResponsePreflightTimeout = timeout
	t.Cleanup(func() {
		codexResponsePreflightTimeout = previous
	})
}

func newCodexPreflightTestResponse(status int, contentType string, body io.ReadCloser) *xrequest.Response {
	return xrequest.NewResponse(&http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       body,
	})
}

func TestPostCodexResponsesRequestBoundsSlowForbiddenBody(t *testing.T) {
	useCodexPreflightTimeout(t, 40*time.Millisecond)

	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"quota exhausted"}`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		upstream.Close()
	}()

	relay := &ProviderRelayService{httpClient: newRelayHTTPClient()}
	startedAt := time.Now()
	resp, err := relay.postCodexResponsesRequest(
		context.Background(),
		upstream.URL,
		nil,
		map[string]string{"Content-Type": "application/json"},
		[]byte(`{"model":"gpt-5","stream":true}`),
		"slow-forbidden",
	)
	elapsed := time.Since(startedAt)
	if err != nil {
		t.Fatalf("postCodexResponsesRequest() error = %v", err)
	}
	if resp == nil || resp.StatusCode() != http.StatusForbidden {
		t.Fatalf("status = %v, want 403", resp)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("slow 403 body blocked for %s", elapsed)
	}
	body, readErr := io.ReadAll(resp.RawResponse.Body)
	if readErr != nil {
		t.Fatalf("read buffered body: %v", readErr)
	}
	if got := string(body); got != `{"error":"quota exhausted"}` {
		t.Fatalf("buffered body = %q", got)
	}
}

func TestBufferCodexErrorResponseTruncatesAtSizeLimit(t *testing.T) {
	body := bytes.Repeat([]byte("x"), codexErrorBodyMaxBytes+1024)
	resp := newCodexPreflightTestResponse(
		http.StatusForbidden,
		"application/json",
		io.NopCloser(bytes.NewReader(body)),
	)
	if err := bufferCodexErrorResponse(context.Background(), resp, "large-error-provider"); err != nil {
		t.Fatalf("bufferCodexErrorResponse() error = %v", err)
	}
	buffered, err := io.ReadAll(resp.RawResponse.Body)
	if err != nil {
		t.Fatalf("read buffered body: %v", err)
	}
	if len(buffered) != codexErrorBodyMaxBytes {
		t.Fatalf("buffered size=%d, want %d", len(buffered), codexErrorBodyMaxBytes)
	}
}

func TestCodexHistoryPreflightTimeoutPassesThroughByteExact(t *testing.T) {
	useCodexPreflightTimeout(t, 40*time.Millisecond)

	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	prefix := strings.Join([]string{
		": keepalive",
		"event: response.created",
		`data: {"type":"response.created","response":{"status":"in_progress","output":[]}}`,
		"",
		"",
	}, "\n")
	tail := strings.Join([]string{
		"event: response.failed",
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"unknown_parameter","param":"input[24].namespace"}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")

	type result struct {
		retry bool
		err   error
	}
	resultCh := make(chan result, 1)
	go func() {
		retry, _, err := codexResponseNeedsProviderHistoryFallback(context.Background(), resp, true, "timeout-provider")
		resultCh <- result{retry: retry, err: err}
	}()
	if _, err := io.WriteString(writer, prefix); err != nil {
		t.Fatalf("write prefix: %v", err)
	}

	select {
	case got := <-resultCh:
		if got.err != nil || got.retry {
			t.Fatalf("preflight result retry=%v err=%v", got.retry, got.err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("preflight did not fail open")
	}
	if !codexResponsePreflightFailedOpen(resp) {
		t.Fatal("timed-out response is not marked fail-open")
	}

	startedAt := time.Now()
	retryNamespace, err := codexResponseNeedsInputNamespaceFallback(context.Background(), resp, true, "timeout-provider")
	if err != nil || retryNamespace {
		t.Fatalf("second preflight retry=%v err=%v", retryNamespace, err)
	}
	if elapsed := time.Since(startedAt); elapsed > 20*time.Millisecond {
		t.Fatalf("second preflight stacked another delay: %s", elapsed)
	}

	writeDone := make(chan error, 1)
	go func() {
		_, writeErr := io.WriteString(writer, tail)
		if writeErr == nil {
			writeErr = writer.Close()
		}
		writeDone <- writeErr
	}()
	body, readErr := io.ReadAll(resp.RawResponse.Body)
	if readErr != nil {
		t.Fatalf("read replay body: %v", readErr)
	}
	if writeErr := <-writeDone; writeErr != nil {
		t.Fatalf("write tail: %v", writeErr)
	}
	if got, want := string(body), prefix+tail; got != want {
		t.Fatalf("replayed body changed:\n got: %q\nwant: %q", got, want)
	}
}

func TestCodexCapacityPreflightTimeoutInspectsBufferedPrefix(t *testing.T) {
	useCodexPreflightTimeout(t, 40*time.Millisecond)

	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	resultCh := make(chan *codexProviderCapacityError, 1)
	errorCh := make(chan error, 1)
	go func() {
		capacityErr, err := codexResponseCapacityFailure(context.Background(), resp, true, "timeout-capacity-provider")
		if err != nil {
			errorCh <- err
			return
		}
		resultCh <- capacityErr
	}()

	prefix := strings.Join([]string{
		"event: response.created",
		`data: {"type":"response.created","response":{"status":"in_progress","output":[]}}`,
		"",
		"event: response.failed",
		`data: {"type":"response.failed","response":{"status":"failed","error":{"message":"Selected model is at capacity. Please try a different model."}}}`,
		"",
	}, "\n")
	if _, err := io.WriteString(writer, prefix); err != nil {
		t.Fatalf("write capacity prefix: %v", err)
	}

	select {
	case err := <-errorCh:
		t.Fatalf("capacity preflight error: %v", err)
	case capacityErr := <-resultCh:
		if capacityErr == nil || capacityErr.Code != "model_at_capacity" {
			t.Fatalf("capacity error = %#v, want model_at_capacity", capacityErr)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("capacity preflight did not inspect buffered timeout prefix")
	}
	_ = writer.Close()
}

func TestCodexCapacityPreflightTimeoutDetectsTruncatedFailure(t *testing.T) {
	useCodexPreflightTimeout(t, 40*time.Millisecond)
	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	resultCh := make(chan *codexProviderCapacityError, 1)
	go func() {
		capacityErr, _ := codexResponseCapacityFailure(context.Background(), resp, true, "truncated-capacity-provider", 80*time.Millisecond)
		resultCh <- capacityErr
	}()
	// Deliberately omit the closing JSON braces/newline. The bounded
	// preflight must still classify an explicit failed capacity envelope.
	_, _ = io.WriteString(writer, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"Selected model is at capacity. Please try a different model.")
	select {
	case capacityErr := <-resultCh:
		if capacityErr == nil || capacityErr.Code != "model_at_capacity" {
			t.Fatalf("capacity error = %#v, want model_at_capacity", capacityErr)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("truncated capacity preflight did not return")
	}
	_ = writer.Close()
}

func TestCodexCapacityPreflightWaitsForLateFailureBeforeOutput(t *testing.T) {
	useCodexPreflightTimeout(t, 20*time.Millisecond)
	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	resultCh := make(chan *codexProviderCapacityError, 1)
	go func() {
		capacityErr, _ := codexResponseCapacityFailure(context.Background(), resp, true, "late-capacity-provider")
		resultCh <- capacityErr
	}()
	_, _ = io.WriteString(writer, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n")
	time.Sleep(35 * time.Millisecond)
	late := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"model_at_capacity\",\"message\":\"Selected model is at capacity. Please try a different model.\"}}}\n\n"
	_, _ = io.WriteString(writer, late)
	select {
	case capacityErr := <-resultCh:
		if capacityErr == nil || capacityErr.Code != "model_at_capacity" {
			t.Fatalf("capacity error = %#v, want model_at_capacity", capacityErr)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("late capacity failure was not detected")
	}
	_ = writer.Close()
}

func TestCodexCapacityPreflightRunsAfterHistoryFailOpen(t *testing.T) {
	body := strings.Join([]string{
		"event: response.failed",
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"model_at_capacity","message":"Selected model is at capacity. Please try a different model."}}}`,
		"",
	}, "\n")
	resp := newCodexPreflightTestResponse(
		http.StatusOK,
		"text/event-stream",
		&replayResponseBody{
			Reader:   strings.NewReader(body),
			Closer:   io.NopCloser(strings.NewReader("")),
			failOpen: true,
		},
	)

	capacityErr, err := codexResponseCapacityFailure(context.Background(), resp, true, "history-fail-open-provider")
	if err != nil {
		t.Fatalf("capacity preflight error: %v", err)
	}
	if capacityErr == nil || capacityErr.Code != "model_at_capacity" {
		t.Fatalf("capacity error = %#v, want model_at_capacity", capacityErr)
	}
}

// The SSE envelope may identify an output delta even when the JSON payload
// omits its `type` field. In that case capacity preflight must stop inspecting
// promptly and pass the stream through instead of waiting for its timeout.
func TestCodexCapacityPreflightStopsOnEnvelopeDeltaWithoutPayloadType(t *testing.T) {
	useCodexPreflightTimeout(t, 200*time.Millisecond)

	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	resultCh := make(chan struct {
		err  *codexProviderCapacityError
		err2 error
	}, 1)
	go func() {
		capacityErr, err := codexResponseCapacityFailure(context.Background(), resp, true, "envelope-delta-provider")
		resultCh <- struct {
			err  *codexProviderCapacityError
			err2 error
		}{capacityErr, err}
	}()

	prefix := "event: response.output_text.delta\ndata: {\"delta_text\":\"partial\"}\n\n"
	if _, err := io.WriteString(writer, prefix); err != nil {
		t.Fatalf("write delta prefix: %v", err)
	}
	select {
	case result := <-resultCh:
		if result.err2 != nil {
			t.Fatalf("capacity preflight error: %v", result.err2)
		}
		if result.err != nil {
			t.Fatalf("envelope delta was treated as capacity failure: %#v", result.err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("envelope delta did not stop capacity preflight promptly")
	}

	tail := "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"model_at_capacity\"}}}\n\n"
	writeDone := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, tail)
		if closeErr := writer.Close(); err == nil {
			err = closeErr
		}
		writeDone <- err
	}()
	body, err := io.ReadAll(resp.RawResponse.Body)
	if err != nil {
		t.Fatalf("read replay body: %v", err)
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("write tail: %v", err)
	}
	if got, want := string(body), prefix+tail; got != want {
		t.Fatalf("replayed body changed:\n got: %q\nwant: %q", got, want)
	}
}

// A mismatched SSE envelope must not hide a capacity failure reported by the
// JSON payload. Payload inspection takes precedence over the envelope event.
func TestCodexCapacityPreflightPayloadFailureOverridesEnvelopeDelta(t *testing.T) {
	body := strings.Join([]string{
		"event: response.output_text.delta",
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"model_at_capacity","message":"Selected model is at capacity. Please try a different model."}}}`,
		"",
	}, "\n")
	resp := newCodexPreflightTestResponse(
		http.StatusOK,
		"text/event-stream",
		io.NopCloser(strings.NewReader(body)),
	)

	capacityErr, err := codexResponseCapacityFailure(context.Background(), resp, true, "mismatched-envelope-provider")
	if err != nil {
		t.Fatalf("capacity preflight error: %v", err)
	}
	if capacityErr == nil || capacityErr.Code != "model_at_capacity" {
		t.Fatalf("capacity error = %#v, want model_at_capacity", capacityErr)
	}
}

func TestCodexHistoryPreflightSizeLimitPassesThroughByteExact(t *testing.T) {
	useCodexPreflightTimeout(t, time.Second)

	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	body := append(bytes.Repeat([]byte(":"), codexHistoryPreflightMaxBytes+123), '\n')

	resultCh := make(chan error, 1)
	go func() {
		retry, _, err := codexResponseNeedsProviderHistoryFallback(context.Background(), resp, true, "large-provider")
		if retry && err == nil {
			err = errors.New("unexpected retry")
		}
		resultCh <- err
	}()
	writeDone := make(chan error, 1)
	go func() {
		_, err := writer.Write(body)
		if err == nil {
			err = writer.Close()
		}
		writeDone <- err
	}()

	select {
	case err := <-resultCh:
		if err != nil {
			t.Fatalf("preflight error: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("size-limited preflight did not fail open")
	}
	replayed, err := io.ReadAll(resp.RawResponse.Body)
	if err != nil {
		t.Fatalf("read replayed body: %v", err)
	}
	if writeErr := <-writeDone; writeErr != nil {
		t.Fatalf("write body: %v", writeErr)
	}
	if !bytes.Equal(replayed, body) {
		t.Fatalf("size fail-open changed body: got=%d want=%d", len(replayed), len(body))
	}
}

func TestCodexHistoryPreflightStopsOnClientCancel(t *testing.T) {
	useCodexPreflightTimeout(t, time.Second)

	reader, writer := io.Pipe()
	resp := newCodexPreflightTestResponse(http.StatusOK, "text/event-stream", reader)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resultCh := make(chan error, 1)
	go func() {
		_, _, err := codexResponseNeedsProviderHistoryFallback(ctx, resp, true, "canceled-provider")
		resultCh <- err
	}()
	if _, err := io.WriteString(writer, ": keepalive\n\n"); err != nil {
		t.Fatalf("write keepalive: %v", err)
	}
	cancel()

	select {
	case err := <-resultCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("preflight error = %v, want context.Canceled", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled preflight did not return")
	}
	_ = writer.Close()
}

func TestCodexHistoryPreflightEmptyStreamStillRetries(t *testing.T) {
	resp := newCodexPreflightTestResponse(
		http.StatusOK,
		"text/event-stream",
		io.NopCloser(strings.NewReader("")),
	)
	retry, reason, err := codexResponseNeedsProviderHistoryFallback(context.Background(), resp, true, "empty-provider")
	if err != nil {
		t.Fatalf("preflight error: %v", err)
	}
	if !retry || reason != "stream_without_output" {
		t.Fatalf("retry=%v reason=%q", retry, reason)
	}
}

func TestCodexNamespacePreflightInspectsFinalLineWithoutNewline(t *testing.T) {
	body := `data: {"type":"response.failed","error":{"code":"unknown_parameter","param":"input[24].namespace"}}`
	resp := newCodexPreflightTestResponse(
		http.StatusOK,
		"text/event-stream",
		io.NopCloser(strings.NewReader(body)),
	)
	retry, err := codexResponseNeedsInputNamespaceFallback(context.Background(), resp, true, "final-line-provider")
	if err != nil {
		t.Fatalf("preflight error: %v", err)
	}
	if !retry {
		t.Fatal("final SSE line was not inspected")
	}
}

func TestAsyncImagePollingDoesNotBlockCodexHeaders(t *testing.T) {
	previousInterval := asyncImagePollInterval
	asyncImagePollInterval = 10 * time.Millisecond
	t.Cleanup(func() {
		asyncImagePollInterval = previousInterval
	})

	var taskReleased atomic.Bool
	pollStarted := make(chan struct{})
	var signalPoll sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"task-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tasks/task-1":
			signalPoll.Do(func() { close(pollStarted) })
			w.Header().Set("Content-Type", "application/json")
			if taskReleased.Load() {
				_, _ = w.Write([]byte(`{"state":"succeeded","data":{"images":[{"url":"https://example.test/image.png"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"state":"pending"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.created\"}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	relay := &ProviderRelayService{httpClient: newRelayHTTPClient()}
	provider := Provider{Name: "shared-upstream", APIURL: upstream.URL, APIKey: "key"}
	gin.SetMode(gin.TestMode)
	imageRecorder := httptest.NewRecorder()
	imageContext, _ := gin.CreateTestContext(imageRecorder)
	imageContext.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-2"}`))

	imageDone := make(chan struct {
		ok  bool
		err error
	}, 1)
	go func() {
		ok, err := relay.forwardOpenAIImageRequest(
			imageContext,
			ProviderKindGPTImage,
			provider,
			"/v1/images/generations",
			nil,
			map[string]string{"Content-Type": "application/json"},
			[]byte(`{"model":"gpt-image-2"}`),
			"gpt-image-2",
			false,
			true,
		)
		imageDone <- struct {
			ok  bool
			err error
		}{ok: ok, err: err}
	}()

	select {
	case <-pollStarted:
	case <-time.After(time.Second):
		t.Fatal("image task did not enter polling")
	}

	startedAt := time.Now()
	codexResp, err := relay.postCodexResponsesRequest(
		context.Background(),
		upstream.URL+"/responses",
		nil,
		map[string]string{"Content-Type": "application/json"},
		[]byte(`{"model":"gpt-5","stream":true}`),
		"shared-upstream",
	)
	if err != nil {
		t.Fatalf("Codex request failed during image polling: %v", err)
	}
	if elapsed := time.Since(startedAt); elapsed > 200*time.Millisecond {
		t.Fatalf("Codex headers waited for image polling: %s", elapsed)
	}
	_ = codexResp.RawResponse.Body.Close()

	taskReleased.Store(true)
	select {
	case result := <-imageDone:
		if result.err != nil || !result.ok {
			t.Fatalf("image request ok=%v err=%v", result.ok, result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("image request did not finish after task release")
	}
}

// codexSSE 构造一段最简的 codex /responses 流式响应，reasoning_tokens 可控。
func codexSSE(reasoningTokens int) []byte {
	return []byte(fmt.Sprintf(
		"event: response.created\ndata: {\"type\":\"response.created\"}\n\n"+
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"+
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":5,\"output_tokens_details\":{\"reasoning_tokens\":%d}}}}\n\n",
		reasoningTokens))
}

func newCodexStreamResponse(body []byte) *xrequest.Response {
	return xrequest.NewResponse(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
	})
}

type closeTrackingResponseBody struct {
	io.Reader
	closed bool
}

func (body *closeTrackingResponseBody) Close() error {
	body.closed = true
	return nil
}

func TestDetectAndNormalizeJSONResponsePreservesBodyAndClose(t *testing.T) {
	for _, test := range []struct {
		name            string
		contentType     string
		body            []byte
		wantJSON        bool
		wantContentType string
	}{
		{
			name:            "JSON mislabeled as SSE",
			contentType:     "text/event-stream",
			body:            []byte(" \r\n{\"output\":[]}"),
			wantJSON:        true,
			wantContentType: "application/json",
		},
		{
			name:            "SSE with correct content type",
			contentType:     "text/event-stream; charset=utf-8",
			body:            []byte("event: response.created\n\ndata: {}\n\n"),
			wantContentType: "text/event-stream",
		},
		{
			name:            "SSE mislabeled as JSON",
			contentType:     "application/json",
			body:            []byte("data: {\"type\":\"response.created\"}\n\n"),
			wantContentType: "text/event-stream",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := &closeTrackingResponseBody{Reader: bytes.NewReader(test.body)}
			resp := xrequest.NewResponse(&http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{test.contentType}},
				Body:       original,
			})

			if got := detectAndNormalizeJSONResponse(resp, true); got != test.wantJSON {
				t.Fatalf("detectAndNormalizeJSONResponse() = %v, want %v", got, test.wantJSON)
			}
			gotBody, err := io.ReadAll(resp.RawResponse.Body)
			if err != nil {
				t.Fatalf("read wrapped response body: %v", err)
			}
			if !bytes.Equal(gotBody, test.body) {
				t.Fatalf("wrapped response body changed: got %q, want %q", gotBody, test.body)
			}
			if original.closed {
				t.Fatal("response body closed before wrapper Close")
			}
			if err := resp.RawResponse.Body.Close(); err != nil {
				t.Fatalf("close wrapped response body: %v", err)
			}
			if !original.closed {
				t.Fatal("wrapper Close did not close original response body")
			}
			if got := resp.RawResponse.Header.Get("Content-Type"); got != test.wantContentType {
				t.Fatalf("normalized content type = %q, want %q", got, test.wantContentType)
			}
		})
	}
}
