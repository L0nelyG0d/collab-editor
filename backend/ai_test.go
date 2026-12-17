package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGemini is a local stand-in for the Gemini API: each call takes the
// next reply; the last one repeats. Tests never reach the real service.
type fakeGemini struct {
	mu      sync.Mutex
	replies []fakeReply
	calls   atomic.Int32
	lastKey string
	lastReq geminiRequest
}

type fakeReply struct {
	status int
	body   string
	delay  time.Duration
}

func okReply(text string) fakeReply {
	b, _ := json.Marshal(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]string{"text": text}}}}}})
	return fakeReply{status: http.StatusOK, body: string(b)}
}

func newFakeGemini(t *testing.T, replies ...fakeReply) (*fakeGemini, *httptest.Server) {
	t.Helper()
	f := &fakeGemini{replies: replies}
	ts := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(ts.Close)
	return f, ts
}

func (f *fakeGemini) serve(w http.ResponseWriter, r *http.Request) {
	n := int(f.calls.Add(1))
	f.mu.Lock()
	reply := f.replies[min(n, len(f.replies))-1]
	f.lastKey = r.Header.Get("x-goog-api-key")
	data, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(data, &f.lastReq)
	f.mu.Unlock()
	if !strings.HasSuffix(r.URL.Path, "/models/test-model:generateContent") || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if reply.delay > 0 {
		select {
		case <-time.After(reply.delay):
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(reply.status)
	_, _ = io.WriteString(w, reply.body)
}

// testGemini returns a client of ts with short timeouts and no backoff.
func testGemini(ts *httptest.Server, clock *fakeClock) *geminiClient {
	c := newGeminiClient("test-key", "test-model", clock.Now)
	c.BaseURL = ts.URL
	c.Timeout = 200 * time.Millisecond
	c.Backoff = func(int) time.Duration { return 0 }
	return c
}

func TestAIRejectsTruncatedGeminiAnswer(t *testing.T) {
	t.Parallel()
	f, ts := newFakeGemini(t, fakeReply{
		status: http.StatusOK,
		body:   `{"candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[{"text":"Partial answer"}]}}]}`,
	})
	got, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "prompt")
	if err == nil || got != "" || f.calls.Load() != 1 {
		t.Fatalf("Generate = %q, %v after %d calls, want empty text and error without retry", got, err, f.calls.Load())
	}
}

func TestGeminiSuccess(t *testing.T) {
	t.Parallel()
	f, ts := newFakeGemini(t, okReply("  A short summary. "))
	c := testGemini(ts, newFakeClock())
	got, err := c.Generate(context.Background(), "prompt text")
	if err != nil || got != "A short summary." {
		t.Fatalf("Generate = %q, %v", got, err)
	}
	if f.lastKey != "test-key" {
		t.Fatalf("key header %q", f.lastKey)
	}
	if len(f.lastReq.Contents) != 1 || f.lastReq.Contents[0].Parts[0].Text != "prompt text" {
		t.Fatalf("request %+v", f.lastReq)
	}
}

func TestGeminiRetriesTransientErrors(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		f, ts := newFakeGemini(t, fakeReply{status: status}, okReply("ok"))
		got, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "p")
		if err != nil || got != "ok" || f.calls.Load() != 2 {
			t.Fatalf("status %d: Generate = %q, %v after %d calls, want ok after 2", status, got, err, f.calls.Load())
		}
	}
}

func TestGeminiGivesUpAfterRetries(t *testing.T) {
	t.Parallel()
	f, ts := newFakeGemini(t, fakeReply{status: http.StatusBadGateway})
	_, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "p")
	var se *aiStatusError
	if !errors.As(err, &se) || se.Status != http.StatusBadGateway {
		t.Fatalf("err = %v, want status 502", err)
	}
	if got := f.calls.Load(); got != 1+geminiRetries {
		t.Fatalf("%d calls, want %d", got, 1+geminiRetries)
	}
}

func TestGeminiDoesNotRetryClientErrors(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden} {
		f, ts := newFakeGemini(t, fakeReply{status: status}, okReply("never"))
		_, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "p")
		if err == nil || f.calls.Load() != 1 {
			t.Fatalf("status %d: err %v after %d calls, want an error after 1", status, err, f.calls.Load())
		}
	}
}

func TestGeminiDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	target, targetServer := newFakeGemini(t, okReply("redirected"))
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetServer.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)

	_, err := testGemini(source, newFakeClock()).Generate(context.Background(), "dummy prompt")
	if got := target.calls.Load(); got != 0 {
		t.Fatalf("redirect target received %d requests, want 0", got)
	}
	var status *aiStatusError
	if !errors.As(err, &status) || status.Status != http.StatusTemporaryRedirect {
		t.Fatalf("Generate error = %v, want status 307", err)
	}
}

func TestGeminiDoesNotRetryRefusedResponseWithTruncatedBody(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(ts.Close)

	_, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "dummy prompt")
	if got := calls.Load(); got != 1 {
		t.Fatalf("HTTP 400 received %d requests, want 1", got)
	}
	if !isRequestRefused(err) {
		t.Fatalf("Generate error = %v, want status 400", err)
	}
}

func TestGeminiTimeout(t *testing.T) {
	t.Parallel()
	f, ts := newFakeGemini(t, fakeReply{status: http.StatusOK, body: "{}", delay: 5 * time.Second})
	start := time.Now()
	_, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "p")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
	if f.calls.Load() != 1+geminiRetries {
		t.Fatalf("%d calls, want %d (each try times out)", f.calls.Load(), 1+geminiRetries)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s, the timeout did not stop the tries", d)
	}
}

func TestGeminiEmptyAnswer(t *testing.T) {
	t.Parallel()
	_, ts := newFakeGemini(t, fakeReply{status: http.StatusOK, body: `{"candidates":[]}`})
	if _, err := testGemini(ts, newFakeClock()).Generate(context.Background(), "p"); !errors.Is(err, errAIEmpty) {
		t.Fatalf("err = %v, want errAIEmpty", err)
	}
}

func TestBreakerOpensAndRecovers(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	f, ts := newFakeGemini(t, fakeReply{status: http.StatusServiceUnavailable})
	c := testGemini(ts, clock)
	c.Retries = 0
	for i := 0; i < breakerThreshold; i++ {
		if _, err := c.Generate(context.Background(), "p"); err == nil {
			t.Fatal("want an error from the failing service")
		}
	}
	if _, err := c.Generate(context.Background(), "p"); !errors.Is(err, errAIUnavailable) {
		t.Fatalf("open breaker: err = %v, want errAIUnavailable", err)
	}
	if got := f.calls.Load(); got != breakerThreshold {
		t.Fatalf("%d calls, want %d: an open breaker must not call", got, breakerThreshold)
	}

	// Half-open: one trial; it fails, so the breaker opens again.
	clock.Advance(breakerCooldown)
	if _, err := c.Generate(context.Background(), "p"); err == nil || errors.Is(err, errAIUnavailable) {
		t.Fatalf("trial: err = %v, want the service's error", err)
	}
	if _, err := c.Generate(context.Background(), "p"); !errors.Is(err, errAIUnavailable) {
		t.Fatalf("after a failed trial: err = %v, want errAIUnavailable", err)
	}

	// The service recovers: the next trial succeeds and closes the breaker.
	f.mu.Lock()
	f.replies = []fakeReply{okReply("back")}
	f.calls.Store(0)
	f.mu.Unlock()
	clock.Advance(breakerCooldown)
	for i := 0; i < 2; i++ {
		if got, err := c.Generate(context.Background(), "p"); err != nil || got != "back" {
			t.Fatalf("call %d after recovery = %q, %v", i, got, err)
		}
	}
}

func TestBreakerIgnoresRefusedInput(t *testing.T) {
	t.Parallel()
	f, ts := newFakeGemini(t, fakeReply{status: http.StatusBadRequest})
	c := testGemini(ts, newFakeClock())
	for i := 0; i < breakerThreshold+2; i++ {
		if _, err := c.Generate(context.Background(), "p"); errors.Is(err, errAIUnavailable) {
			t.Fatalf("call %d: breaker opened on refused input", i)
		}
	}
	if got := f.calls.Load(); got != breakerThreshold+2 {
		t.Fatalf("%d calls, want %d", got, breakerThreshold+2)
	}
}

func TestBreakerAllowsOneTrial(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	b := newBreaker(clock.Now, 1, time.Minute)
	generation, allowed := b.allow()
	if !allowed {
		t.Fatal("closed breaker refused a request")
	}
	b.record(generation, outcomeFailure)
	if _, allowed := b.allow(); allowed {
		t.Fatal("open breaker allowed a call")
	}
	clock.Advance(time.Minute)
	probe, allowed := b.allow()
	if !allowed {
		t.Fatal("half-open breaker refused the trial")
	}
	if _, allowed := b.allow(); allowed {
		t.Fatal("half-open breaker allowed a second call during the trial")
	}
	b.record(probe, outcomeNeutral)
	if _, allowed := b.allow(); !allowed {
		t.Fatal("a neutral trial must free the half-open slot")
	}
}

func TestBreakerIgnoresStaleCompletions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		result outcome
	}{
		{"success", outcomeSuccess},
		{"failure", outcomeFailure},
		{"neutral", outcomeNeutral},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newFakeClock()
			b := newBreaker(clock.Now, 1, time.Minute)
			stale, firstAllowed := b.allow()
			generation, secondAllowed := b.allow()
			if !firstAllowed || !secondAllowed {
				t.Fatal("closed breaker did not admit both requests")
			}
			b.record(generation, outcomeFailure)
			clock.Advance(time.Minute)
			if _, allowed := b.allow(); !allowed {
				t.Fatal("half-open breaker refused the probe")
			}
			b.record(stale, tc.result)
			clock.Advance(time.Minute)
			if _, allowed := b.allow(); allowed {
				t.Fatal("a stale completion released the probe slot")
			}
		})
	}
}

// stubAI answers every prompt with a fixed reply.
type stubAI struct {
	text   string
	err    error
	prompt atomic.Value
}

func (s *stubAI) Generate(_ context.Context, prompt string) (string, error) {
	s.prompt.Store(prompt)
	return s.text, s.err
}

func TestAIActionDisabledWithoutKey(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Doc")["id"].(string)
	c.expect("POST", "/api/documents/"+id+"/ai", map[string]string{"action": "summarize", "text": "x"}, http.StatusServiceUnavailable)
}

func TestAIAction(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	ai := &stubAI{text: "Summary."}
	env.srv.AI = ai
	s := env.sharedDoc()
	path := "/api/documents/" + s.id + "/ai"

	s.owner.expectBody("POST", path, map[string]string{"action": "summarize", "text": "Long text"}, http.StatusOK, map[string]any{"text": "Summary."})
	if p, _ := ai.prompt.Load().(string); !strings.Contains(p, "<text>\nLong text\n</text>") || !strings.HasPrefix(p, aiPrompts["summarize"]) {
		t.Fatalf("prompt %q", p)
	}
	s.editor.expect("POST", path, map[string]string{"action": "improve", "text": "teh text"}, http.StatusOK)

	tests := []struct {
		name string
		c    *client
		body any
		want int
	}{
		{"anonymous", env.client(), map[string]string{"action": "summarize", "text": "x"}, http.StatusUnauthorized},
		{"viewer", s.viewer, map[string]string{"action": "summarize", "text": "x"}, http.StatusForbidden},
		{"outsider", s.outsider, map[string]string{"action": "summarize", "text": "x"}, http.StatusNotFound},
		{"unknown action", s.owner, map[string]string{"action": "translate", "text": "x"}, http.StatusBadRequest},
		{"blank text", s.owner, map[string]string{"action": "summarize", "text": " \n "}, http.StatusBadRequest},
		{"text too long", s.owner, map[string]string{"action": "summarize", "text": strings.Repeat("ж", aiMaxText+1)}, http.StatusBadRequest},
	}
	for _, tc := range tests {
		if r := tc.c.do("POST", path, tc.body); r.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, r.Code, r.Raw, tc.want)
		}
	}
	s.owner.expect("POST", path, map[string]string{"action": "summarize", "text": strings.Repeat("ж", aiMaxText)}, http.StatusOK)
}

func TestAIActionErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	path := "/api/documents/" + c.createDoc("Doc")["id"].(string) + "/ai"
	body := map[string]string{"action": "summarize", "text": "x"}
	for _, tc := range []struct {
		err  error
		want int
		body string
	}{
		{errAIUnavailable, http.StatusServiceUnavailable, "ai_unavailable"},
		{&aiStatusError{Status: http.StatusBadGateway}, http.StatusServiceUnavailable, "the AI service is unavailable, try again later"},
		{&aiStatusError{Status: http.StatusBadRequest}, http.StatusUnprocessableEntity, "the AI service could not process this text"},
		{errAIEmpty, http.StatusUnprocessableEntity, "the AI service could not process this text"},
	} {
		env.srv.AI = &stubAI{err: tc.err}
		c.expectBody("POST", path, body, tc.want, map[string]any{"error": tc.body})
	}
}

func TestAIActionRateLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.AI = &stubAI{text: "ok"}
	env.srv.AIPerUser = 2
	c, _ := env.registered()
	path := "/api/documents/" + c.createDoc("Doc")["id"].(string) + "/ai"
	body := map[string]string{"action": "summarize", "text": "x"}
	c.expect("POST", path, body, http.StatusOK)
	c.expect("POST", path, body, http.StatusOK)
	r := c.expect("POST", path, body, http.StatusTooManyRequests)
	if r.Header.Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
	other, _ := env.registered()
	otherPath := "/api/documents/" + other.createDoc("Doc")["id"].(string) + "/ai"
	other.expect("POST", otherPath, body, http.StatusOK)
}

func TestAIErrorLogOmitsUpstreamErrorDetails(t *testing.T) {
	t.Parallel()
	const upstreamDetail = "dummy upstream detail"
	logs := &logBuffer{}
	rl := &requestLog{base: newLogger(logs)}
	req := httptest.NewRequest(http.MethodPost, "/api/documents/doc/ai", nil)
	req = req.WithContext(context.WithValue(req.Context(), requestLogKey{}, rl))
	res := httptest.NewRecorder()

	writeAIError(res, req, errors.New(upstreamDetail))
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", res.Code)
	}
	log := logs.String()
	if !strings.Contains(log, "ai upstream request failed") || strings.Contains(log, upstreamDetail) {
		t.Fatalf("unexpected log: %s", log)
	}
}
