// Package server is splitta's HTTP server: it implements the generated API and wires it up.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alexedwards/scs/v2"

	"github.com/flyingunicorn/fortnox"
	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/store"
)

// Config is what the server needs to know about where it runs.
type Config struct {
	// AppURL is where the frontend is. The browser is sent there after signing in, and it is the
	// one other origin allowed to make state-changing requests. https here turns on Secure
	// cookies and HSTS.
	AppURL string
	// Fortnox is the integration, as a service account with every scope splitta uses. Signing in
	// as a person asks for less (personScopes).
	Fortnox fortnox.OAuth
	// FortnoxAPIURL overrides Fortnox's API, for tests. Empty means the real one.
	FortnoxAPIURL string
	// SourceOrgNumber is the company whose costs are split. People sign in to it.
	SourceOrgNumber string
	// Allowed are the emails, in lower case, of who may sign in.
	Allowed map[string]bool
	// SessionLifetime is how long a sign-in lasts at most; SessionIdleTimeout ends it sooner
	// if it goes unused.
	SessionLifetime    time.Duration
	SessionIdleTimeout time.Duration
	Store              *store.DB
}

// Server implements api.StrictServerInterface.
type Server struct {
	config   Config
	https    bool
	sessions *scs.SessionManager
	// signins holds a sign-in or a connecting in progress, until it ends (see signins.go).
	signins *scs.SessionManager

	// refreshing holds one lock per company, so its refresh token is used once (see fortnox.go).
	refreshMu  sync.Mutex
	refreshing map[int64]*sync.Mutex

	rows *rowCache

	// invoicing is held while invoices are made, retried or forgotten: one at a time.
	invoicing sync.Mutex
}

var _ api.StrictServerInterface = (*Server)(nil)

// New makes a server. Sessions are kept in memory, so a restart signs everyone out.
func New(config Config) *Server {
	config.AppURL = strings.TrimSuffix(config.AppURL, "/")
	https := strings.HasPrefix(config.AppURL, "https://")

	sessions := scs.New()
	sessions.Lifetime = config.SessionLifetime
	sessions.IdleTimeout = config.SessionIdleTimeout
	cookie(sessions, "splitta_session", https)

	signins := scs.New()
	signins.Store = newSignInStore(maxSignIns)
	signins.Lifetime = signInLifetime
	cookie(signins, "splitta_signin", https)

	return &Server{
		config: config, https: https, sessions: sessions, signins: signins,
		refreshing: map[int64]*sync.Mutex{}, rows: newRowCache(rowCacheLifetime),
	}
}

// cookie sets how a session manager's cookie is sent, and what it answers when its store fails.
func cookie(m *scs.SessionManager, name string, https bool) {
	m.Cookie.HttpOnly = true
	// Lax rather than Strict: the callback is a navigation from Fortnox, and it has to carry the
	// cookie that holds the sign-in's state.
	m.Cookie.SameSite = http.SameSiteLaxMode
	m.Cookie.Path = "/"
	m.Cookie.Secure = https
	m.Cookie.Name = name

	if https {
		// __Host- makes the browser refuse the cookie unless it is Secure, has Path=/ and names
		// no Domain, so a sibling subdomain cannot set or overwrite it.
		m.Cookie.Name = "__Host-" + name
	}

	m.ErrorFunc = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.ErrorContext(r.Context(), "session error", "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// problem is an error the client is told about, with its status. Anything else is a 500 whose
// details stay in the log.
type problem struct {
	status  int
	message string
}

func (p *problem) Error() string { return p.message }

func badRequest(format string, args ...any) error {
	return &problem{status: http.StatusBadRequest, message: fmt.Sprintf(format, args...)}
}

// Handler is the whole HTTP surface.
func (s *Server) Handler() (http.Handler, error) {
	strict := api.NewStrictHandlerWithOptions(s, nil, api.StrictHTTPServerOptions{
		// The details stay in the log: a parse error can describe more of the server than a
		// client needs to know.
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.InfoContext(r.Context(), "invalid request", "path", r.URL.Path, "err", err)
			writeError(w, http.StatusBadRequest, "invalid request")
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			if p := (*problem)(nil); errors.As(err, &p) {
				slog.InfoContext(r.Context(), "request refused", "path", r.URL.Path, "status", p.status, "err", p.message)
				writeError(w, p.status, p.message)

				return
			}

			slog.ErrorContext(r.Context(), "request failed", "path", r.URL.Path, "err", err)
			writeError(w, http.StatusInternalServerError, "internal error")
		},
	})

	mux := http.NewServeMux()
	api.HandlerFromMux(strict, mux)

	sameOrigin, err := crossOrigin(s.config.AppURL)
	if err != nil {
		return nil, fmt.Errorf("app url %q: %w", s.config.AppURL, err)
	}

	// Outermost first: every response is logged and carries the headers, a panic anywhere
	// below is still a logged 500, and a refused request never reaches the session store.
	var h http.Handler = s.sessions.LoadAndSave(s.signins.LoadAndSave(s.requireSession(mux)))
	h = sameOrigin(h)
	h = limitBody(h)
	h = securityHeaders(s.https)(h)
	h = recoverPanics(h)
	h = logRequests(h)

	return h, nil
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(api.Error{Error: message})
}
