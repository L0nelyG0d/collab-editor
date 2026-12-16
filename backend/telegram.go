package main

// Telegram Bot API notifications for document access requests (#339, course
// §2.5). Uses plain net/http with the same resilience rules as ai.go:
// 10 s timeout per try, up to 2 retries with exponential backoff and jitter on
// transient errors, a circuit breaker (5 failures -> 30 s cooldown), no
// redirects, bounded response reads, and strict token redaction.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	telegramDefaultURL  = "https://api.telegram.org"
	telegramTimeout     = 10 * time.Second
	telegramRetries     = 2
	telegramMaxResponse = 1 << 20
)

// errTelegramUnavailable: the circuit breaker is open; no call was made.
var errTelegramUnavailable = errors.New("telegram: service unavailable")

// telegramStatusError is an HTTP error status from the Telegram Bot API.
type telegramStatusError struct{ Status int }

func (e *telegramStatusError) Error() string {
	return fmt.Sprintf("telegram: status %d", e.Status)
}

// redactedError wraps err so Error() never exposes the bot token while
// preserving errors.Is / errors.As behavior via Unwrap.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// redactTelegramToken replaces any occurrence of token in s with [REDACTED].
func redactTelegramToken(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "[REDACTED]")
}

func redactTelegramError(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	msg := redactTelegramToken(err.Error(), token)
	if msg == err.Error() {
		return err
	}
	return &redactedError{msg: msg, err: err}
}

// accessNotifier sends an access-request notification to a document owner.
// Server.Telegram is nil when TELEGRAM_BOT_TOKEN is unset.
type accessNotifier interface {
	NotifyAccessRequest(ctx context.Context, chatID, requesterUsername, docTitle string) error
}

// telegramClient calls the Telegram Bot API sendMessage method.
type telegramClient struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	Timeout time.Duration
	Retries int
	// Backoff is the wait before retry n (1, 2, ...).
	Backoff func(n int) time.Duration
	breaker *breaker
}

func newTelegramClient(token, baseURL string, now func() time.Time) *telegramClient {
	if baseURL == "" {
		baseURL = telegramDefaultURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	if now == nil {
		now = time.Now
	}
	return &telegramClient{
		BaseURL: baseURL,
		Token:   token,
		HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		Timeout: telegramTimeout,
		Retries: telegramRetries,
		Backoff: func(n int) time.Duration {
			base := 500 * time.Millisecond << (n - 1)
			return base + time.Duration(rand.Int64N(int64(base/2)))
		},
		breaker: newBreaker(now, breakerThreshold, breakerCooldown),
	}
}

type telegramSendMessageRequest struct {
	ChatID string `json:"chat_id"`
	Text   string `json:"text"`
}

func formatAccessRequestMessage(requesterUsername, docTitle string) string {
	return fmt.Sprintf("Access requested by %s for document %q", requesterUsername, docTitle)
}

// NotifyAccessRequest sends a plain-text sendMessage notification to chatID.
// A failure counts toward the breaker unless the caller left or Telegram
// returned a non-429 4xx error (for example bad chat_id or blocked bot).
func (c *telegramClient) NotifyAccessRequest(ctx context.Context, chatID, requesterUsername, docTitle string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	generation, allowed := c.breaker.allow()
	if !allowed {
		return errTelegramUnavailable
	}
	text := formatAccessRequestMessage(requesterUsername, docTitle)
	err := c.tryAll(ctx, chatID, text)
	switch {
	case ctx.Err() != nil || isTelegramClientError(err):
		c.breaker.record(generation, outcomeNeutral)
	case err == nil:
		c.breaker.record(generation, outcomeSuccess)
	default:
		c.breaker.record(generation, outcomeFailure)
	}
	return err
}

func (c *telegramClient) tryAll(ctx context.Context, chatID, text string) error {
	var err error
	for n := 0; n <= c.Retries; n++ {
		if n > 0 && !sleepContext(ctx, c.Backoff(n)) {
			return ctx.Err()
		}
		var retry bool
		retry, err = c.try(ctx, chatID, text)
		if err == nil || !retry || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// try makes one sendMessage call. retry reports whether another try may
// succeed: network errors, timeouts, 429 and 5xx.
func (c *telegramClient) try(ctx context.Context, chatID, text string) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	body, err := json.Marshal(telegramSendMessageRequest{ChatID: chatID, Text: text})
	if err != nil {
		return false, err
	}
	endpoint := c.BaseURL + "/bot" + url.PathEscape(c.Token) + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, redactTelegramError(err, c.Token)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		var transportErr *net.OpError
		var dnsErr *net.DNSError
		retry := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) ||
			errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &transportErr) || errors.As(err, &dnsErr)
		return retry, redactTelegramError(err, c.Token)
	}
	defer res.Body.Close() //nolint:errcheck
	if res.StatusCode != http.StatusOK {
		retry := res.StatusCode == http.StatusTooManyRequests ||
			(res.StatusCode >= http.StatusInternalServerError && res.StatusCode < 600)
		return retry, &telegramStatusError{Status: res.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, telegramMaxResponse+1))
	if err != nil {
		return true, redactTelegramError(err, c.Token)
	}
	if len(data) > telegramMaxResponse {
		return false, errors.New("telegram: response too large")
	}
	var resp struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return false, fmt.Errorf("telegram: decode response: %w", err)
	}
	if !resp.OK {
		return false, errors.New("telegram: api returned ok=false")
	}
	return false, nil
}

// isTelegramClientError reports a non-429 4xx response (bad chat_id, blocked
// bot), which does not indicate a Telegram outage.
func isTelegramClientError(err error) bool {
	var se *telegramStatusError
	return errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && se.Status != http.StatusTooManyRequests
}
