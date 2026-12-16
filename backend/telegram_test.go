package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeTelegramReply struct {
	status int
	body   string
	delay  time.Duration
}

type fakeTelegram struct {
	mu       sync.Mutex
	replies  []fakeTelegramReply
	calls    atomic.Int32
	lastPath string
	lastReq  telegramSendMessageRequest
	received chan telegramSendMessageRequest
}

func telegramOKReply() fakeTelegramReply {
	return fakeTelegramReply{status: http.StatusOK, body: `{"ok":true,"result":{"message_id":1}}`}
}

func newFakeTelegram(t *testing.T, replies ...fakeTelegramReply) (*fakeTelegram, *httptest.Server) {
	t.Helper()
	if len(replies) == 0 {
		replies = []fakeTelegramReply{telegramOKReply()}
	}
	f := &fakeTelegram{
		replies:  replies,
		received: make(chan telegramSendMessageRequest, 16),
	}
	ts := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(ts.Close)
	return f, ts
}

func (f *fakeTelegram) serve(w http.ResponseWriter, r *http.Request) {
	n := int(f.calls.Add(1))
	f.mu.Lock()
	reply := f.replies[min(n, len(f.replies))-1]
	f.lastPath = r.URL.Path
	data, _ := io.ReadAll(r.Body)
	var req telegramSendMessageRequest
	_ = json.Unmarshal(data, &req)
	f.lastReq = req
	f.mu.Unlock()

	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/sendMessage") {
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
	if reply.status == http.StatusOK {
		select {
		case f.received <- req:
		default:
		}
	}
}

func testTelegram(ts *httptest.Server, clock *fakeClock) *telegramClient {
	c := newTelegramClient("test-bot-token", ts.URL, clock.Now)
	c.Timeout = 200 * time.Millisecond
	c.Backoff = func(int) time.Duration { return 0 }
	return c
}

func TestTelegramSendMessageSuccess(t *testing.T) {
	t.Parallel()
	f, ts := newFakeTelegram(t, telegramOKReply())
	c := testTelegram(ts, newFakeClock())

	err := c.NotifyAccessRequest(context.Background(), "-100987654", "alice", "Project Plan")
	if err != nil {
		t.Fatalf("NotifyAccessRequest = %v", err)
	}
	if f.lastPath != "/bottest-bot-token/sendMessage" {
		t.Fatalf("path = %q, want /bottest-bot-token/sendMessage", f.lastPath)
	}
	if f.lastReq.ChatID != "-100987654" {
		t.Fatalf("chat_id = %q, want -100987654", f.lastReq.ChatID)
	}
	if !strings.Contains(f.lastReq.Text, "alice") || !strings.Contains(f.lastReq.Text, "Project Plan") {
		t.Fatalf("text = %q, want requester and title", f.lastReq.Text)
	}
}

func TestTelegramRetriesTransientErrors(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		f, ts := newFakeTelegram(t, fakeTelegramReply{status: status}, telegramOKReply())
		err := testTelegram(ts, newFakeClock()).NotifyAccessRequest(context.Background(), "123", "alice", "Doc")
		if err != nil || f.calls.Load() != 2 {
			t.Fatalf("status %d: err = %v after %d calls, want nil after 2", status, err, f.calls.Load())
		}
	}
}

func TestTelegramGivesUpAfterRetries(t *testing.T) {
	t.Parallel()
	f, ts := newFakeTelegram(t, fakeTelegramReply{status: http.StatusBadGateway})
	err := testTelegram(ts, newFakeClock()).NotifyAccessRequest(context.Background(), "123", "alice", "Doc")
	var se *telegramStatusError
	if !errors.As(err, &se) || se.Status != http.StatusBadGateway {
		t.Fatalf("err = %v, want status 502", err)
	}
	if got := f.calls.Load(); got != 1+telegramRetries {
		t.Fatalf("%d calls, want %d", got, 1+telegramRetries)
	}
}

func TestTelegramDoesNotRetryClientErrors(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden} {
		f, ts := newFakeTelegram(t, fakeTelegramReply{status: status}, telegramOKReply())
		err := testTelegram(ts, newFakeClock()).NotifyAccessRequest(context.Background(), "123", "alice", "Doc")
		if err == nil || f.calls.Load() != 1 {
			t.Fatalf("status %d: err = %v after %d calls, want error after 1", status, err, f.calls.Load())
		}
	}
}

func TestTelegramDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	target, targetServer := newFakeTelegram(t, telegramOKReply())
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetServer.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(source.Close)

	err := testTelegram(source, newFakeClock()).NotifyAccessRequest(context.Background(), "123", "alice", "Doc")
	if got := target.calls.Load(); got != 0 {
		t.Fatalf("redirect target received %d requests, want 0", got)
	}
	var se *telegramStatusError
	if !errors.As(err, &se) || se.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want status 307", err)
	}
}

func TestTelegramTimeout(t *testing.T) {
	t.Parallel()
	f, ts := newFakeTelegram(t, fakeTelegramReply{status: http.StatusOK, body: `{"ok":true}`, delay: 5 * time.Second})
	start := time.Now()
	err := testTelegram(ts, newFakeClock()).NotifyAccessRequest(context.Background(), "123", "alice", "Doc")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
	if f.calls.Load() != 1+telegramRetries {
		t.Fatalf("%d calls, want %d", f.calls.Load(), 1+telegramRetries)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s, timeout did not stop tries", d)
	}
}

func TestTelegramBreakerOpensAndRecovers(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	f, ts := newFakeTelegram(t, fakeTelegramReply{status: http.StatusServiceUnavailable})
	c := testTelegram(ts, clock)
	c.Retries = 0

	for i := 0; i < breakerThreshold; i++ {
		if err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc"); err == nil {
			t.Fatal("want error from failing service")
		}
	}
	if err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc"); !errors.Is(err, errTelegramUnavailable) {
		t.Fatalf("open breaker: err = %v, want errTelegramUnavailable", err)
	}
	if got := f.calls.Load(); got != breakerThreshold {
		t.Fatalf("%d calls, want %d", got, breakerThreshold)
	}

	clock.Advance(breakerCooldown)
	if err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc"); err == nil || errors.Is(err, errTelegramUnavailable) {
		t.Fatalf("trial: err = %v, want upstream error", err)
	}
	if err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc"); !errors.Is(err, errTelegramUnavailable) {
		t.Fatalf("after failed trial: err = %v, want errTelegramUnavailable", err)
	}

	f.mu.Lock()
	f.replies = []fakeTelegramReply{telegramOKReply()}
	f.calls.Store(0)
	f.mu.Unlock()
	clock.Advance(breakerCooldown)
	for i := 0; i < 2; i++ {
		if err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc"); err != nil {
			t.Fatalf("call %d after recovery = %v", i, err)
		}
	}
}

func TestTelegramBreakerIgnoresClientErrors(t *testing.T) {
	t.Parallel()
	f, ts := newFakeTelegram(t, fakeTelegramReply{status: http.StatusForbidden})
	c := testTelegram(ts, newFakeClock())
	for i := 0; i < breakerThreshold+2; i++ {
		if err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc"); errors.Is(err, errTelegramUnavailable) {
			t.Fatalf("call %d: breaker opened on 403", i)
		}
	}
	if got := f.calls.Load(); got != breakerThreshold+2 {
		t.Fatalf("%d calls, want %d", got, breakerThreshold+2)
	}
}

func TestTelegramTokenRedactionInErrorsAndLogs(t *testing.T) {
	t.Parallel()
	const secretToken = "999999:SECRET_BOT_TOKEN_XYZ"
	_, ts := newFakeTelegram(t)
	// Close the server immediately so HTTP.Do returns a *url.Error containing the full URL.
	ts.Close()

	c := newTelegramClient(secretToken, ts.URL, newFakeClock().Now)
	c.Retries = 0
	err := c.NotifyAccessRequest(context.Background(), "123", "alice", "Doc")
	if err == nil {
		t.Fatal("expected network error against closed server")
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("error leaked token: %s", err.Error())
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error, got: %s", err.Error())
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logTelegramErrorWith(logger, err)
	if strings.Contains(buf.String(), secretToken) {
		t.Fatalf("log leaked token: %s", buf.String())
	}
}

func TestTelegramConfigFromEnv(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"DATABASE_URL":          "postgres://user:pass@localhost/db",
		"JWT_SECRET":            strings.Repeat("a", 32),
		"TELEGRAM_BOT_TOKEN":    "tok-123",
		"TELEGRAM_API_BASE_URL": "http://127.0.0.1:9999",
	}
	cfg, err := configFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("configFromEnv = %v", err)
	}
	if cfg.TelegramBotToken != "tok-123" || cfg.TelegramAPIBaseURL != "http://127.0.0.1:9999" {
		t.Fatalf("unexpected telegram config: %+v", cfg)
	}
}

func TestSetTelegramAndMe(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	unauth := env.client()
	unauth.expect("PUT", "/api/me/telegram", map[string]string{"chatId": "12345"}, http.StatusUnauthorized)

	c, _ := env.registered()
	me := c.expect("GET", "/api/me", nil, http.StatusOK)
	if _, has := me.Body["telegramChatId"]; has {
		t.Fatalf("expected telegramChatId omitted when unset, got %v", me.Body)
	}

	invalidCases := []struct {
		name   string
		chatID string
	}{
		{"letters", "abc123"},
		{"decimal", "12.34"},
		{"double minus", "--123"},
		{"too long", strings.Repeat("1", 33)},
		{"spaces inside", "123 456"},
	}
	for _, tc := range invalidCases {
		c.expect("PUT", "/api/me/telegram", map[string]string{"chatId": tc.chatID}, http.StatusBadRequest)
	}

	validCases := []struct {
		input string
		want  string
	}{
		{"123456789", "123456789"},
		{"  -1001234567890  ", "-1001234567890"},
	}
	for _, tc := range validCases {
		updated := c.expect("PUT", "/api/me/telegram", map[string]string{"chatId": tc.input}, http.StatusOK)
		if updated.Body["telegramChatId"] != tc.want {
			t.Fatalf("PUT /api/me/telegram(%q) = %v, want %q", tc.input, updated.Body["telegramChatId"], tc.want)
		}
		gotMe := c.expect("GET", "/api/me", nil, http.StatusOK)
		if gotMe.Body["telegramChatId"] != tc.want {
			t.Fatalf("GET /api/me = %v, want telegramChatId %q", gotMe.Body, tc.want)
		}
	}

	// Empty string unlinks.
	unlinked := c.expect("PUT", "/api/me/telegram", map[string]string{"chatId": "   "}, http.StatusOK)
	if _, has := unlinked.Body["telegramChatId"]; has {
		t.Fatalf("expected telegramChatId omitted after empty unlink, got %v", unlinked.Body)
	}

	// Re-link, then unlink with JSON null.
	c.expect("PUT", "/api/me/telegram", map[string]string{"chatId": "42"}, http.StatusOK)
	unlinkedNull := c.expect("PUT", "/api/me/telegram", map[string]any{"chatId": nil}, http.StatusOK)
	if _, has := unlinkedNull.Body["telegramChatId"]; has {
		t.Fatalf("expected telegramChatId omitted after null unlink, got %v", unlinkedNull.Body)
	}
	gotMe := c.expect("GET", "/api/me", nil, http.StatusOK)
	if _, has := gotMe.Body["telegramChatId"]; has {
		t.Fatalf("expected GET /api/me to omit telegramChatId after unlink, got %v", gotMe.Body)
	}
}

func TestRequestAccessTelegramNotification(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	f, ts := newFakeTelegram(t, telegramOKReply())
	env.srv.Telegram = testTelegram(ts, newFakeClock())

	owner, _ := env.registered()
	requester, reqUser := env.registered()
	other, _ := env.registered()

	// Owner links Telegram chat ID.
	owner.expect("PUT", "/api/me/telegram", map[string]string{"chatId": "987654321"}, http.StatusOK)

	doc := owner.createDoc("Secret Spec")
	docID := doc["id"].(string)

	// First access request: 202 immediately, sends 1 Telegram message.
	res := requester.expect("POST", "/api/documents/"+docID+"/access-requests", nil, http.StatusAccepted)
	if len(res.Raw) != 0 {
		t.Fatalf("POST access-requests body = %q, want empty", res.Raw)
	}
	select {
	case msg := <-f.received:
		if msg.ChatID != "987654321" {
			t.Fatalf("chat_id = %q, want 987654321", msg.ChatID)
		}
		if !strings.Contains(msg.Text, reqUser.Username) || !strings.Contains(msg.Text, "Secret Spec") {
			t.Fatalf("text = %q, want %q and %q", msg.Text, reqUser.Username, "Secret Spec")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Telegram notification")
	}

	// Duplicate access request: still 202, no second Telegram message.
	requester.expect("POST", "/api/documents/"+docID+"/access-requests", nil, http.StatusAccepted)
	env.srv.Shutdown()
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("calls after duplicate request = %d, want 1", got)
	}

	// Non-existent doc: 202, no Telegram message.
	other.expect("POST", "/api/documents/00000000-0000-0000-0000-000000000000/access-requests", nil, http.StatusAccepted)
	env.srv.Shutdown()
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("calls after non-existent doc = %d, want 1", got)
	}

	// Owner unlinks Telegram: new request from other sends no Telegram message.
	owner.expect("PUT", "/api/me/telegram", map[string]any{"chatId": nil}, http.StatusOK)
	other.expect("POST", "/api/documents/"+docID+"/access-requests", nil, http.StatusAccepted)
	env.srv.Shutdown()
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("calls when owner has no telegramChatId = %d, want 1", got)
	}
}

func TestRequestAccessTelegramUnconfiguredNoOp(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	// env.srv.Telegram is nil by default (TELEGRAM_BOT_TOKEN unset).
	owner, _ := env.registered()
	requester, _ := env.registered()
	owner.expect("PUT", "/api/me/telegram", map[string]string{"chatId": "111222"}, http.StatusOK)
	docID := owner.createDoc("No Token Doc")["id"].(string)

	requester.expect("POST", "/api/documents/"+docID+"/access-requests", nil, http.StatusAccepted)
	env.srv.Shutdown()
}
