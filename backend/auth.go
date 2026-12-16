package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	// sessionCookie is the session cookie without Secure (plain-HTTP
	// localhost). With Secure it is hostSessionCookie: the __Host- prefix
	// makes the browser refuse it unless it is Secure, Path=/ and has no
	// Domain, so no sibling subdomain (dev.collabeditor.com) can set or
	// shadow production's session (#294).
	sessionCookie     = "session"
	hostSessionCookie = "__Host-session"
	sessionTTL        = 7 * 24 * time.Hour // cookie Max-Age and JWT exp
	minPassword       = 8
	maxPassword       = 72 // bcrypt ignores bytes beyond 72
)

var (
	usernameRE       = regexp.MustCompile(`^[a-z0-9_-]{3,32}$`)
	telegramChatIDRE = regexp.MustCompile(`^-?[0-9]{1,32}$`)
)

// bcryptCost is the password hash work factor; only tests lower it.
var bcryptCost = bcrypt.DefaultCost

// dummyHash lets an unknown username cost the same bcrypt time as a wrong
// password, so response times do not reveal which usernames exist.
var dummyHash = sync.OnceValue(func() []byte {
	h, _ := bcrypt.GenerateFromPassword([]byte("not a real password"), bcryptCost)
	return h
})

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type userJSON struct {
	ID             int64   `json:"id"`
	Username       string  `json:"username"`
	TelegramChatID *string `json:"telegramChatId,omitempty"`
}

// User is the authenticated caller.
type User struct {
	ID             int64
	Username       string
	TelegramChatID *string
}

type userCtxKey struct{}

// userFrom returns the user requireAuth put in the request context.
func userFrom(ctx context.Context) User {
	u, _ := ctx.Value(userCtxKey{}).(User)
	return u
}

// requireAuth runs h only for a valid session, else answers 401.
func (s *Server) requireAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok, err := s.authenticate(r)
		if err != nil {
			internalError(w, r, err)
			return
		}
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		setLogUser(r.Context(), u.ID)
		h(w, r.WithContext(context.WithValue(r.Context(), userCtxKey{}, u)))
	}
}

// authenticate resolves the session cookie to an existing user. A missing,
// invalid or expired token, or a deleted user, is (zero, false, nil); only
// database failures are errors.
func (s *Server) authenticate(r *http.Request) (User, bool, error) {
	// Only the cookie of this mode: a Secure server never reads a plain
	// "session" cookie, which a sibling subdomain could set for the parent
	// domain. Sessions issued before #294 log in again.
	c, err := r.Cookie(s.sessionCookieName())
	if err != nil || c.Value == "" {
		return User{}, false, nil
	}
	var claims jwt.RegisteredClaims
	_, err = jwt.ParseWithClaims(c.Value, &claims,
		func(*jwt.Token) (any, error) { return s.JWTSecret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithTimeFunc(s.Now),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return User{}, false, nil
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return User{}, false, nil
	}
	u, err := userByID(r.Context(), s.DB, id)
	if errors.Is(err, errNotFound) {
		return User{}, false, nil
	}
	if err != nil {
		return User{}, false, err
	}
	return u, true, nil
}

func (s *Server) issueToken(userID int64) (string, error) {
	now := s.Now()
	return jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   strconv.FormatInt(userID, 10),
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(sessionTTL)),
	}).SignedString(s.JWTSecret)
}

// sessionCookieName is the session cookie's name for this server's mode.
func (s *Server) sessionCookieName() string {
	if s.CookieSecure {
		return hostSessionCookie
	}
	return sessionCookie
}

// setSessionCookie sets the session cookie: host-only (no Domain), Path=/,
// and with Secure named __Host-session (see hostSessionCookie).
func (s *Server) setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	// nosemgrep: cookie-missing-secure -- Secure is CookieSecure: COOKIE_SECURE, or unless APP_ENV=development when unset
	http.SetCookie(w, &http.Cookie{
		Name: s.sessionCookieName(), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.CookieSecure,
	})
}

// startSession issues the session cookie and answers {id,username}.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, status int, u userJSON) {
	setLogUser(r.Context(), u.ID)
	token, err := s.issueToken(u.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.setSessionCookie(w, token, int(sessionTTL/time.Second))
	writeJSON(w, status, u)
}

// register handles POST /api/register.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	wait, err := s.limiter.take(r.Context(), []string{registerKey(clientIP(r, s.TrustedProxies))}, []int{s.RateLimits.RegisterPerIP})
	if err != nil {
		limiterDown(w, r, err)
		return
	}
	if wait > 0 {
		tooMany(w, wait)
		return
	}
	var req credentials
	if !decodeJSON(w, r, &req) {
		return
	}
	switch {
	case !validUsername(req.Username):
		writeError(w, http.StatusBadRequest, "username must be 3 to 32 characters: a-z, 0-9, _ and -")
		return
	case len(req.Password) < minPassword || len(req.Password) > maxPassword:
		writeError(w, http.StatusBadRequest, "password must be 8 to 72 bytes")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcryptCost)
	if err != nil {
		internalError(w, r, err)
		return
	}
	id, err := createUser(r.Context(), s.DB, req.Username, string(hash))
	if errors.Is(err, errConflict) {
		writeError(w, http.StatusConflict, "username already taken")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.setKnownDeviceCookie(w, req.Username)
	s.startSession(w, r, http.StatusCreated, userJSON{ID: id, Username: req.Username})
}

// login handles POST /api/login.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req credentials
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "username and password are required")
		return
	}
	// No account can have such a name: answer like an unknown user without
	// creating limiter keys for arbitrary strings.
	if !validUsername(req.Username) {
		writeError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	knownDevice := s.isKnownDevice(r, req.Username)
	keys, limits := s.RateLimits.loginKeys(clientIP(r, s.TrustedProxies), req.Username, knownDevice)
	wait, err := s.limiter.take(r.Context(), keys, limits)
	if err != nil {
		limiterDown(w, r, err)
		return
	}
	if wait > 0 {
		tooMany(w, wait)
		return
	}
	id, hash, err := userForLogin(r.Context(), s.DB, req.Username)
	found := err == nil
	if err != nil && !errors.Is(err, errNotFound) {
		if gerr := s.limiter.giveBack(r.Context(), keys...); gerr != nil {
			requestLogger(r.Context()).Warn("rate limiter: give back", slog.Any("error", gerr))
		}
		internalError(w, r, err)
		return
	}
	if !found {
		hash = string(dummyHash())
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil || !found {
		writeError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	// Success: the IP and the username get this attempt back, and the
	// user's failures from this IP are forgotten (one statement). If that
	// fails the counts stay higher than needed: the login still succeeds.
	if err := s.limiter.settle(r.Context(), keys[1:], keys[:1]); err != nil {
		requestLogger(r.Context()).Warn("rate limiter: give back", slog.Any("error", err))
	}
	s.setKnownDeviceCookie(w, req.Username)
	s.startSession(w, r, http.StatusOK, userJSON{ID: id, Username: req.Username})
}

// logout handles POST /api/logout; it works with or without a session.
func (s *Server) logout(w http.ResponseWriter, _ *http.Request) {
	s.setSessionCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

// me handles GET /api/me.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	writeJSON(w, http.StatusOK, userJSON{ID: u.ID, Username: u.Username, TelegramChatID: u.TelegramChatID})
}

type telegramLinkRequest struct {
	ChatID *string `json:"chatId"`
}

// setTelegram handles PUT /api/me/telegram: links or unlinks a Telegram chat ID.
func (s *Server) setTelegram(w http.ResponseWriter, r *http.Request) {
	var req telegramLinkRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var chatID *string
	if req.ChatID != nil {
		trimmed := strings.TrimSpace(*req.ChatID)
		if trimmed != "" {
			if !telegramChatIDRE.MatchString(trimmed) {
				writeError(w, http.StatusBadRequest, "chatId must be 1 to 32 digits, optionally prefixed with -")
				return
			}
			chatID = &trimmed
		}
	}
	u := userFrom(r.Context())
	if err := setTelegramChatID(r.Context(), s.DB, u.ID, chatID); err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, userJSON{ID: u.ID, Username: u.Username, TelegramChatID: chatID})
}

// internalError logs err with the request's IDs and answers 500.
func internalError(w http.ResponseWriter, r *http.Request, err error) {
	requestLogger(r.Context()).Error("internal error", slog.Any("error", err))
	writeError(w, http.StatusInternalServerError, "internal error")
}
