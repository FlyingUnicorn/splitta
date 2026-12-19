package server

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// maxBodyBytes caps a request body. Nothing the API takes yet comes close; raise it when
// something does, on that route rather than here.
const maxBodyBytes = 1 << 20

// securityHeaders sets what every response from the API carries.
//
// The API answers with JSON and redirects, never with a page, so the policy is the strictest
// there is: nothing may load, frame or be framed. The frontend is a separate origin's concern
// in production and carries its own policy where it is served.
func securityHeaders(https bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			// Nothing about a request is worth telling the next site, and the callback URL
			// carries an authorisation code.
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			// Responses are one person's data: keep them out of shared caches and the
			// back-forward cache.
			h.Set("Cache-Control", "no-store")
			// The legacy XSS auditor is gone from browsers and could be abused where it was
			// not; 0 turns it off in any that still have it.
			h.Set("X-XSS-Protection", "0")

			if https {
				// Not preload: getting a domain off the browsers' preload lists takes months,
				// so that is a decision for when the production domain is settled.
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}

			next.ServeHTTP(w, r)
		})
	}
}

// crossOrigin refuses state-changing requests (anything but GET, HEAD, OPTIONS) that a browser
// says came from another site. The session cookie being SameSite=Lax already keeps it off such
// requests; this is the second lock on the same door.
//
// The app's own origin is trusted explicitly, since in production it need not be the API's.
func crossOrigin(appURL string) (func(http.Handler) http.Handler, error) {
	protection := http.NewCrossOriginProtection()
	if err := protection.AddTrustedOrigin(appURL); err != nil {
		return nil, err
	}

	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.WarnContext(r.Context(), "refused cross-origin request",
			"method", r.Method, "path", r.URL.Path, "origin", r.Header.Get("Origin"))
		writeError(w, http.StatusForbidden, "cross-origin request refused")
	}))

	return protection.Handler, nil
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// recoverPanics turns a panic into a 500 and a log line with the stack, instead of a dropped
// connection.
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler { //nolint:errorlint // recover gives the value panicked with, never wrapped
					panic(v)
				}

				slog.ErrorContext(r.Context(), "panic", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
				writeError(w, http.StatusInternalServerError, "internal error")
			}
		}()

		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// logRequests logs one line per request. The path only, never the query: the callback's query
// holds the authorisation code.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(rec, r)

		slog.InfoContext(r.Context(), "request",
			"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"duration", time.Since(start).Round(time.Millisecond))
	})
}
