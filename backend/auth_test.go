package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

func TestRegister(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c := env.client()
	name := uniqueName(t)
	cleanupUser(t, name)

	r := c.do("POST", "/api/register", map[string]string{"username": name, "password": "password123"})
	if r.Code != http.StatusCreated || r.Body["username"] != name || r.Body["id"] == nil {
		t.Fatalf("register = %d %s", r.Code, r.Raw)
	}
	setCookie := setCookieLine(r.Header, sessionCookie)
	for _, want := range []string{"session=", "HttpOnly", "SameSite=Lax", "Path=/", "Max-Age=604800"} {
		if !strings.Contains(setCookie, want) {
			t.Errorf("Set-Cookie %q lacks %q", setCookie, want)
		}
	}
	if strings.Contains(setCookie, "Secure") {
		t.Errorf("Set-Cookie %q is Secure although CookieSecure is false", setCookie)
	}

	var hash string
	if err := env.srv.DB.QueryRow(context.Background(), "SELECT password_hash FROM users WHERE username = $1", name).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$2") || bcrypt.CompareHashAndPassword([]byte(hash), []byte("password123")) != nil {
		t.Errorf("password_hash %q is not a bcrypt hash of the password", hash)
	}

	me := c.do("GET", "/api/me", nil)
	if me.Code != http.StatusOK || me.Body["username"] != name || me.Body["id"] != r.Body["id"] {
		t.Fatalf("me after register = %d %s", me.Code, me.Raw)
	}

	dup := env.client().do("POST", "/api/register", map[string]string{"username": name, "password": "otherpassword"})
	if dup.Code != http.StatusConflict || dup.Body["error"] == nil {
		t.Fatalf("duplicate register = %d %s, want 409", dup.Code, dup.Raw)
	}
}

func TestRegisterValidation(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tests := []struct {
		name     string
		body     any
		hdr      []string
		wantCode int
	}{
		{"username too short", map[string]string{"username": "ab", "password": "password123"}, nil, 400},
		{"username too long", map[string]string{"username": strings.Repeat("a", 33), "password": "password123"}, nil, 400},
		{"username uppercase", map[string]string{"username": "Alice_x", "password": "password123"}, nil, 400},
		{"username bad char", map[string]string{"username": "al.ice", "password": "password123"}, nil, 400},
		{"username missing", map[string]string{"password": "password123"}, nil, 400},
		{"password 7 bytes", map[string]string{"username": "valid_name", "password": "1234567"}, nil, 400},
		{"password 73 bytes", map[string]string{"username": "valid_name", "password": strings.Repeat("p", 73)}, nil, 400},
		{"malformed JSON", `{"username":`, nil, 400},
		{"not JSON", "username=a&password=b", []string{"Content-Type", "application/x-www-form-urlencoded"}, 415},
		{"text/plain", `{"username":"valid_name","password":"password123"}`, []string{"Content-Type", "text/plain"}, 415},
		{"foreign origin", map[string]string{"username": "valid_name", "password": "password123"}, []string{"Origin", "https://evil.example"}, 403},
		{"null origin", map[string]string{"username": "valid_name", "password": "password123"}, []string{"Origin", "null"}, 403},
		{"body too large", `{"username":"` + strings.Repeat("a", maxJSONBody) + `"}`, nil, 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env.expireRateLimits() // stay clear of the register rate limit
			r := env.client().do("POST", "/api/register", tt.body, tt.hdr...)
			if r.Code != tt.wantCode || r.Body["error"] == nil {
				t.Fatalf("register = %d %s, want %d with error", r.Code, r.Raw, tt.wantCode)
			}
		})
	}
	var n int
	if err := env.srv.DB.QueryRow(context.Background(), "SELECT count(*) FROM users WHERE username = 'valid_name'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("rejected registrations created %d users (err %v)", n, err)
	}
}

func TestRegisterPasswordLengthBounds(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	for _, pw := range []string{strings.Repeat("p", 8), strings.Repeat("p", 72)} {
		name := uniqueName(t)
		cleanupUser(t, name)
		r := env.client().do("POST", "/api/register", map[string]string{"username": name, "password": pw})
		if r.Code != http.StatusCreated {
			t.Errorf("register with %d-byte password = %d %s, want 201", len(pw), r.Code, r.Raw)
		}
	}
}

func TestSameOriginAllowed(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	name := uniqueName(t)
	cleanupUser(t, name)
	r := env.client().do("POST", "/api/register", map[string]string{"username": name, "password": "password123"},
		"Origin", env.ts.URL)
	if r.Code != http.StatusCreated {
		t.Fatalf("register with same Origin = %d %s", r.Code, r.Raw)
	}
}

func TestLogin(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, u := env.registered()

	tests := []struct {
		name     string
		body     any
		wantCode int
	}{
		{"right password", map[string]string{"username": u.Username, "password": "password123"}, 200},
		{"wrong password", map[string]string{"username": u.Username, "password": "password124"}, 401},
		{"unknown user", map[string]string{"username": uniqueName(t), "password": "password123"}, 401},
		{"impossible username", map[string]string{"username": "NOT VALID", "password": "password123"}, 401},
		{"missing password", map[string]string{"username": u.Username}, 400},
		{"missing username", map[string]string{"password": "password123"}, 400},
		{"malformed JSON", `[`, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := env.client()
			r := c.do("POST", "/api/login", tt.body)
			if r.Code != tt.wantCode {
				t.Fatalf("login = %d %s, want %d", r.Code, r.Raw, tt.wantCode)
			}
			if tt.wantCode != 200 {
				if r.Body["error"] == nil || c.cookie() != "" {
					t.Fatalf("failed login: body %s, cookie %q", r.Raw, c.cookie())
				}
				return
			}
			if r.Body["username"] != u.Username || int64(r.Body["id"].(float64)) != u.ID {
				t.Fatalf("login body %s, want %+v", r.Raw, u)
			}
			if sc := setCookieLine(r.Header, sessionCookie); !strings.Contains(sc, "HttpOnly") {
				t.Fatalf("login cookie not HttpOnly: %q", sc)
			}
			if me := c.do("GET", "/api/me", nil); me.Code != 200 || me.Body["username"] != u.Username {
				t.Fatalf("me after login = %d %s", me.Code, me.Raw)
			}
		})
	}
}

func TestLoginRateLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, u := env.registered()
	wrong := map[string]string{"username": u.Username, "password": "wrong-password"}
	right := map[string]string{"username": u.Username, "password": "password123"}

	for i := range loginPerUserIP {
		if r := env.client().do("POST", "/api/login", wrong); r.Code != 401 {
			t.Fatalf("failure %d = %d, want 401", i+1, r.Code)
		}
	}
	// Throttled now, even with the right password.
	r := env.client().do("POST", "/api/login", right)
	if r.Code != http.StatusTooManyRequests || r.Body["error"] == nil {
		t.Fatalf("login after %d failures = %d %s, want 429", loginPerUserIP, r.Code, r.Raw)
	}
	if secs, err := strconv.Atoi(r.Header.Get("Retry-After")); err != nil || secs < 1 {
		t.Fatalf("Retry-After = %q", r.Header.Get("Retry-After"))
	}

	env.expireRateLimits()
	if r := env.client().do("POST", "/api/login", right); r.Code != 200 {
		t.Fatalf("login after the window = %d %s, want 200", r.Code, r.Raw)
	}
	// A success forgets the user's failures.
	for i := range loginPerUserIP - 1 {
		if r := env.client().do("POST", "/api/login", wrong); r.Code != 401 {
			t.Fatalf("failure %d after success = %d, want 401", i+1, r.Code)
		}
	}
	if r := env.client().do("POST", "/api/login", right); r.Code != 200 {
		t.Fatalf("login = %d, want 200", r.Code)
	}
}

func TestLoginRateLimitPerIP(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	for i := range loginPerIP {
		body := map[string]string{"username": "nobody_" + strconv.Itoa(i), "password": "password123"}
		if r := env.client().do("POST", "/api/login", body); r.Code != 401 {
			t.Fatalf("attempt %d = %d, want 401", i+1, r.Code)
		}
	}
	r := env.client().do("POST", "/api/login", map[string]string{"username": "nobody_x", "password": "password123"})
	if r.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt over the IP limit = %d, want 429", r.Code)
	}
}

func TestRegisterRateLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	for i := range registerPerIP {
		// Invalid bodies count too: each attempt could have cost a hash.
		if r := env.client().do("POST", "/api/register", map[string]string{"username": "x"}); r.Code != 400 {
			t.Fatalf("attempt %d = %d, want 400", i+1, r.Code)
		}
	}
	name := uniqueName(t)
	cleanupUser(t, name)
	body := map[string]string{"username": name, "password": "password123"}
	if r := env.client().do("POST", "/api/register", body); r.Code != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Fatalf("register over the limit = %d %s, want 429 with Retry-After", r.Code, r.Raw)
	}
	env.expireRateLimits()
	if r := env.client().do("POST", "/api/register", body); r.Code != http.StatusCreated {
		t.Fatalf("register after the window = %d %s, want 201", r.Code, r.Raw)
	}
}

func TestLogout(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()

	if r := c.do("POST", "/api/logout", nil, "Origin", "https://evil.example"); r.Code != http.StatusForbidden {
		t.Fatalf("logout from foreign origin = %d, want 403", r.Code)
	}
	if me := c.do("GET", "/api/me", nil); me.Code != 200 {
		t.Fatalf("session lost after rejected logout: %d", me.Code)
	}

	r := c.do("POST", "/api/logout", nil)
	if r.Code != http.StatusNoContent {
		t.Fatalf("logout = %d %s, want 204", r.Code, r.Raw)
	}
	if sc := setCookieLine(r.Header, sessionCookie); !strings.Contains(sc, "session=;") || !strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("logout Set-Cookie = %q, want the session cleared", sc)
	}
	if me := c.do("GET", "/api/me", nil); me.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout = %d, want 401", me.Code)
	}
	// Without a session logout still succeeds.
	if r := env.client().do("POST", "/api/logout", nil); r.Code != http.StatusNoContent {
		t.Fatalf("anonymous logout = %d, want 204", r.Code)
	}
}

func TestMeRejectsBadSessions(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, u := env.registered()
	sub := strconv.FormatInt(u.ID, 10)
	sign := func(method jwt.SigningMethod, key any, claims jwt.RegisteredClaims) string {
		s, err := jwt.NewWithClaims(method, claims).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	now := env.clock.Now()
	valid := jwt.RegisteredClaims{Subject: sub, ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour))}
	tests := []struct {
		name  string
		token string
		want  int
	}{
		{"valid", sign(jwt.SigningMethodHS256, testSecret, valid), 200},
		{"no cookie", "", 401},
		{"garbage", "not-a-jwt", 401},
		{"other secret", sign(jwt.SigningMethodHS256, []byte("another-secret-0123456789abcdef0123"), valid), 401},
		// nosemgrep: jwt-go-none-algorithm -- negative test: the alg-none token must be rejected with 401
		{"alg none", sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid), 401},
		{"expired", sign(jwt.SigningMethodHS256, testSecret, jwt.RegisteredClaims{Subject: sub, ExpiresAt: jwt.NewNumericDate(now.Add(-time.Second))}), 401},
		{"no expiry", sign(jwt.SigningMethodHS256, testSecret, jwt.RegisteredClaims{Subject: sub}), 401},
		{"unknown user", sign(jwt.SigningMethodHS256, testSecret, jwt.RegisteredClaims{Subject: "0", ExpiresAt: valid.ExpiresAt}), 401},
		{"non-numeric subject", sign(jwt.SigningMethodHS256, testSecret, jwt.RegisteredClaims{Subject: "x", ExpiresAt: valid.ExpiresAt}), 401},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := []string{}
			if tt.token != "" {
				hdr = []string{"Cookie", sessionCookie + "=" + tt.token}
			}
			r := env.client().do("GET", "/api/me", nil, hdr...)
			if r.Code != tt.want {
				t.Fatalf("me = %d %s, want %d", r.Code, r.Raw, tt.want)
			}
			if tt.want == 401 && r.Body["error"] != "authentication required" {
				t.Fatalf("me body = %s", r.Raw)
			}
		})
	}
}

func TestSessionExpiresAfterSevenDays(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	env.clock.Advance(sessionTTL - time.Minute)
	if r := c.do("GET", "/api/me", nil); r.Code != 200 {
		t.Fatalf("me just before expiry = %d, want 200", r.Code)
	}
	env.clock.Advance(2 * time.Minute)
	if r := c.do("GET", "/api/me", nil); r.Code != 401 {
		t.Fatalf("me after expiry = %d, want 401", r.Code)
	}
}

// cookieMode is one way a release configures its cookies (TestSecureCookie).
type cookieMode struct {
	name         string
	appEnv       string
	cookieSecure string // COOKIE_SECURE; "" leaves it unset
	secure       bool
	session      string // name of the session cookie
}

// TestSecureCookie checks the attributes of the session and known-device
// cookies for each way a release is configured. #294: dev is public on
// HTTPS with APP_ENV=development, so COOKIE_SECURE decides the Secure
// attribute once it is set, and a Secure session cookie is __Host-session
// (Secure, Path=/, no Domain) so that a sibling subdomain cannot shadow it.
func TestSecureCookie(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	for _, mode := range []cookieMode{
		{name: "production", appEnv: "production", secure: true, session: "__Host-session"},
		{name: "development", appEnv: "development", secure: false, session: "session"},
		{name: "development behind HTTPS (#294)", appEnv: "development", cookieSecure: "true", secure: true, session: "__Host-session"},
		{name: "COOKIE_SECURE=false", appEnv: "production", cookieSecure: "false", secure: false, session: "session"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			testCookieMode(t, db, mode)
		})
	}
}

func testCookieMode(t *testing.T, db *pgxpool.Pool, mode cookieMode) {
	env := map[string]string{
		"APP_ENV":       mode.appEnv,
		"COOKIE_SECURE": mode.cookieSecure,
		"DATABASE_URL":  db.Config().ConnString(),
		"JWT_SECRET":    string(testSecret),
	}
	cfg, err := configFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(db, []byte(cfg.JWTSecret), cfg.CookieSecure)
	t.Cleanup(srv.Shutdown)
	handler := srv.Handler()
	serve := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	username := uniqueName(t)
	cleanupUser(t, username)
	body := `{"username":` + strconv.Quote(username) + `,"password":"password123"}`
	// Login uses the user created by the preceding registration.
	for _, endpoint := range []struct {
		name   string
		status int
	}{
		{name: "register", status: http.StatusCreated},
		{name: "login", status: http.StatusOK},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			rec := serve(http.MethodPost, "/api/"+endpoint.name, body)
			if rec.Code != endpoint.status {
				t.Fatalf("status = %d, want %d", rec.Code, endpoint.status)
			}
			checkCookie(t, rec.Header(), mode.session, "/", mode.secure)
			checkCookie(t, rec.Header(), knownDeviceCookie, "/api/login", mode.secure)
		})
	}

	// The session works under its own name only: a Secure server does not
	// read a plain "session" cookie, which any sibling subdomain could set
	// for the parent domain (shadowing or fixing the session). Sessions
	// issued before #294 therefore log in again.
	rec := serve(http.MethodPost, "/api/login", body)
	issued, err := http.ParseSetCookie(setCookieLine(rec.Header(), mode.session))
	if err != nil {
		t.Fatalf("login set no %s cookie: %v", mode.session, err)
	}
	if r := serve(http.MethodGet, "/api/me", "", &http.Cookie{Name: mode.session, Value: issued.Value}); r.Code != http.StatusOK {
		t.Errorf("me with %s = %d, want 200", mode.session, r.Code)
	}
	if mode.secure {
		if r := serve(http.MethodGet, "/api/me", "", &http.Cookie{Name: "session", Value: issued.Value}); r.Code != http.StatusUnauthorized {
			t.Errorf("me with a plain session cookie on a Secure server = %d, want 401", r.Code)
		}
	}

	// Logout clears the cookie under the same name and attributes, so the
	// browser replaces it.
	rec = serve(http.MethodPost, "/api/logout", "", &http.Cookie{Name: mode.session, Value: issued.Value})
	cleared, err := http.ParseSetCookie(setCookieLine(rec.Header(), mode.session))
	if err != nil {
		t.Fatalf("logout did not clear %s: %v (Set-Cookie: %q)", mode.session, err, rec.Header().Values("Set-Cookie"))
	}
	if cleared.MaxAge >= 0 || cleared.Value != "" || cleared.Secure != mode.secure || cleared.Path != "/" {
		t.Errorf("logout Set-Cookie = %+v, want %s cleared with Secure:%t Path:/", cleared, mode.session, mode.secure)
	}
}

// checkCookie checks the Set-Cookie for name: HttpOnly, SameSite=Lax, the
// path, no Domain (host-only) and the Secure attribute.
func checkCookie(t *testing.T, h http.Header, name, path string, secure bool) {
	t.Helper()
	cookie, err := http.ParseSetCookie(setCookieLine(h, name))
	if err != nil {
		t.Errorf("%s cookie missing or invalid: %v (Set-Cookie: %q)", name, err, h.Values("Set-Cookie"))
		return
	}
	if cookie.Secure != secure {
		t.Errorf("%s Secure = %t, want %t", name, cookie.Secure, secure)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != path || cookie.Domain != "" {
		t.Errorf("%s attributes = HttpOnly:%t SameSite:%v Path:%q Domain:%q, want HttpOnly:true SameSite:Lax Path:%q no Domain",
			name, cookie.HttpOnly, cookie.SameSite, cookie.Path, cookie.Domain, path)
	}
}
