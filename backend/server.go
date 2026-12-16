package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
)

// maxJSONBody caps request bodies of the JSON endpoints.
const maxJSONBody = 64 << 10

// defaultBodyReadTimeout bounds how long reading one request body may take.
// It is set per request that has a body, never as http.Server.ReadTimeout,
// which would also cut off long-lived WebSocket connections.
const defaultBodyReadTimeout = 60 * time.Second

// Server holds the dependencies shared by all handlers.
type Server struct {
	DB           *pgxpool.Pool
	JWTSecret    []byte
	CookieSecure bool             // Secure attribute on the cookies; with it the session cookie is __Host-session
	Now          func() time.Time // injectable clock
	// BodyReadTimeout bounds reading a request body (408 when exceeded).
	BodyReadTimeout time.Duration
	// StaticDir, when set, holds the built frontend served for every GET
	// outside /api and /healthz (see static.go).
	StaticDir string
	// TrustedProxies are the peers whose X-Forwarded-For is believed when
	// finding the client address for rate limits (see clientIP).
	TrustedProxies []netip.Prefix

	// Limits bound what is stored per user and document (limits.go).
	Limits limits
	// RateLimits bound login and register attempts (ratelimit.go).
	RateLimits rateLimits

	// AI runs the AI actions (ai.go); nil when GEMINI_API_KEY is not set,
	// and the endpoint answers 503. AIPerUser: AI requests per user and
	// rate-limit window.
	AI        aiGenerator
	AIPerUser int

	// Telegram sends access-request notifications (telegram.go); nil when
	// TELEGRAM_BOT_TOKEN is not set.
	Telegram  accessNotifier
	notifySem chan struct{}
	notifyWG  sync.WaitGroup

	// Log receives the service logs (logging.go); nil means slog.Default().
	Log *slog.Logger
	// Tracer makes the request spans (tracing.go); nil: tracing is off.
	Tracer trace.Tracer

	limiter *limiter
	hub     *hub
}

const maxNotifyConcurrency = 16

// NewServer returns a Server using the real clock.
func NewServer(db *pgxpool.Pool, jwtSecret []byte, cookieSecure bool) *Server {
	s := &Server{
		DB:              db,
		JWTSecret:       jwtSecret,
		CookieSecure:    cookieSecure,
		Now:             time.Now,
		BodyReadTimeout: defaultBodyReadTimeout,
		Limits:          defaultLimits,
		RateLimits:      defaultRateLimits,
		AIPerUser:       aiPerUser,
		notifySem:       make(chan struct{}, maxNotifyConcurrency),
	}
	s.limiter = newLimiter(db, func() time.Duration { return s.RateLimits.Window })
	s.hub = newHub(db)
	s.hub.maxStorage = func() int64 { return s.Limits.StoragePerUser }
	s.hub.logger = s.logger
	return s
}

// Shutdown closes every sync connection (1001) and waits for in-flight
// notifications to finish; HTTP shutdown does not track hijacked WebSocket
// connections.
func (s *Server) Shutdown() {
	s.hub.shutdown()
	s.notifyWG.Wait()
}

// Handler returns the HTTP routes of the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /api/register", s.register)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/me", s.requireAuth(s.me))
	mux.HandleFunc("PUT /api/me/telegram", s.requireAuth(s.setTelegram))
	mux.HandleFunc("GET /api/documents", s.requireAuth(s.listDocuments))
	mux.HandleFunc("POST /api/documents", s.requireAuth(s.createDocument))
	mux.HandleFunc("GET /api/documents/{id}", s.requireAuth(s.getDocument))
	mux.HandleFunc("PATCH /api/documents/{id}", s.requireAuth(s.renameDocument))
	mux.HandleFunc("DELETE /api/documents/{id}", s.requireAuth(s.deleteDocument))
	mux.HandleFunc("GET /api/documents/{id}/ws", s.requireAuth(s.syncSocket))
	mux.HandleFunc("POST /api/documents/{id}/ai", s.requireAuth(s.aiAction))
	mux.HandleFunc("GET /api/documents/{id}/members", s.requireAuth(s.listMembers))
	mux.HandleFunc("PUT /api/documents/{id}/members/{username}", s.requireAuth(s.setMember))
	mux.HandleFunc("DELETE /api/documents/{id}/members/{username}", s.requireAuth(s.removeMember))
	mux.HandleFunc("PUT /api/documents/{id}/link-access", s.requireAuth(s.setLinkAccess))
	mux.HandleFunc("POST /api/documents/{id}/restore", s.requireAuth(s.restoreDocument))
	mux.HandleFunc("POST /api/documents/{id}/duplicate", s.requireAuth(s.duplicateDocument))
	mux.HandleFunc("POST /api/documents/{id}/access-requests", s.requireAuth(s.requestAccess))
	mux.HandleFunc("GET /api/documents/{id}/access-requests", s.requireAuth(s.listAccessRequests))
	mux.HandleFunc("POST /api/documents/{id}/access-requests/{username}/approve", s.requireAuth(s.approveAccessRequest))
	mux.HandleFunc("DELETE /api/documents/{id}/access-requests/{username}", s.requireAuth(s.denyAccessRequest))
	mux.HandleFunc("POST /api/documents/{id}/transfer", s.requireAuth(s.transferOwnership))
	mux.HandleFunc("GET /api/documents/{id}/versions", s.requireAuth(s.listVersions))
	mux.HandleFunc("POST /api/documents/{id}/versions", s.requireAuth(s.saveVersion))
	mux.HandleFunc("GET /api/documents/{id}/versions/{versionId}", s.requireAuth(s.getVersion))
	mux.HandleFunc("DELETE /api/documents/{id}/versions/{versionId}", s.requireAuth(s.deleteVersion))
	if s.StaticDir != "" {
		mux.Handle("/", staticHandler(s.StaticDir))
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	return s.logRequests(mux, s.guardWrites(mux))
}

// guardWrites rejects state-changing requests from a foreign Origin (403) and
// state-changing requests whose body is not JSON (415). Together with the
// SameSite=Lax cookie this is the CSRF defence. It also puts a read deadline
// of BodyReadTimeout on every request that has a body.
func (s *Server) guardWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 && s.BodyReadTimeout > 0 {
			// Not supported by every ResponseWriter (tests); then no deadline.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.BodyReadTimeout))
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !sameOrigin(r) {
				writeError(w, http.StatusForbidden, "foreign origin")
				return
			}
			if r.ContentLength != 0 {
				mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if mt != "application/json" {
					writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin reports whether the request has no Origin header or one whose
// host (with port) equals the Host the request was sent to. Browsers send
// Origin on every cross-site write, so a missing header is not a browser
// attack.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false // includes the opaque origin "null"
	}
	return strings.EqualFold(u.Host, r.Host)
}

// decodeJSON reads the request body (at most maxJSONBody) into v. On
// failure it writes 400 (or 413 for an oversized body) and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONLimit(w, r, v, maxJSONBody)
}

// decodeJSONLimit is decodeJSON with a body limit of limit bytes.
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			writeError(w, http.StatusRequestTimeout, "request body took too long")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// healthz answers 200 while the database answers a ping, else 503.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.DB.Ping(ctx); err != nil {
		requestLogger(r.Context()).Error("healthz: database ping", slog.Any("error", err))
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		writerLogger(w).Warn("write response", slog.Any("error", err))
	}
}

// writeError writes the API error shape {"error":"<message>"}.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
