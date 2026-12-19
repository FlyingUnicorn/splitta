// Command splitta runs the API server. It is configured from the environment; see .env.example.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	nmail "net/mail"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/flyingunicorn/fortnox"
	"notvoid.se/splitta/backend/internal/server"
	"notvoid.se/splitta/backend/internal/store"
)

// callbackPath is where the API serves the Fortnox callback. It is fixed by api/openapi.yaml,
// so the configured redirect URL has to end in it.
const callbackPath = "/fnx/redirect"

var orgNumber = regexp.MustCompile(`^[0-9]{6}-[0-9]{4}$`)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	// Everything is required, so a deploy that forgets a setting fails at startup rather than
	// running on a development value.
	var missing []string

	required := func(key string) string {
		v := os.Getenv(key)
		if v == "" {
			missing = append(missing, key)
		}

		return v
	}

	addr := required("SPLITTA_ADDR")
	appURL := required("SPLITTA_APP_URL")
	clientID := required("SPLITTA_FORTNOX_CLIENT_ID")
	clientSecret := required("SPLITTA_FORTNOX_CLIENT_SECRET")
	scopes := strings.Fields(required("SPLITTA_FORTNOX_SCOPES"))
	redirectURL := required("SPLITTA_FORTNOX_REDIRECT_URL")
	databasePath := required("SPLITTA_DATABASE")
	source := required("SPLITTA_SOURCE_ORG_NUMBER")
	allowed := required("SPLITTA_ALLOWED_EMAILS")

	if len(missing) > 0 {
		return fmt.Errorf("not set: %s (see .env.example)", strings.Join(missing, ", "))
	}

	// Optional: info unless set, debug to see what splitta asks Fortnox.
	if level := os.Getenv("SPLITTA_LOG_LEVEL"); level != "" {
		var l slog.Level
		if err := l.UnmarshalText([]byte(level)); err != nil {
			return fmt.Errorf("SPLITTA_LOG_LEVEL must be debug, info, warn or error; got %q", level)
		}

		slog.SetLogLoggerLevel(l)
	}

	// Whether it is https decides Secure cookies and HSTS.
	if u, err := url.Parse(appURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("SPLITTA_APP_URL must be the frontend's URL, e.g. http://localhost:5010; got %q", appURL)
	}

	if u, err := url.Parse(redirectURL); err != nil || u.Path != callbackPath {
		return fmt.Errorf("SPLITTA_FORTNOX_REDIRECT_URL %q must end in %s", redirectURL, callbackPath)
	}

	// Fortnox writes it with the dash.
	if !orgNumber.MatchString(source) {
		return fmt.Errorf("SPLITTA_SOURCE_ORG_NUMBER must be as Fortnox writes it, e.g. 556677-8899; got %q", source)
	}

	emails := map[string]bool{}

	for _, e := range strings.FieldsFunc(allowed, func(r rune) bool { return r == ',' || r == ' ' }) {
		if a, err := nmail.ParseAddress(e); err != nil || a.Name != "" {
			return fmt.Errorf("SPLITTA_ALLOWED_EMAILS: %q is not a bare email address", e)
		}

		emails[strings.ToLower(e)] = true
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, databasePath)
	if err != nil {
		return fmt.Errorf("SPLITTA_DATABASE: %w", err)
	}
	defer db.Close()

	config := server.Config{
		AppURL: appURL,
		Fortnox: fortnox.OAuth{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectURL,
			Scopes:       scopes,
			// The zero AsUser: connecting a company authorises its service account. Signing in
			// is as the person, with fewer scopes (server/auth.go).
		},
		SourceOrgNumber: source,
		Allowed:         emails,
		// A session never outlives the 45 days of a refresh token; not that it holds one.
		SessionLifetime:    30 * 24 * time.Hour,
		SessionIdleTimeout: 7 * 24 * time.Hour,
		Store:              db,
	}

	handler, err := server.New(config).Handler()
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       10 * time.Second,
		// Reading a month's vouchers is a request per voucher, at most 25 per 5 seconds: a
		// thousand vouchers take over three minutes.
		WriteTimeout:   5 * time.Minute,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
	}

	errs := make(chan error, 1)

	go func() {
		slog.Info("serving", "addr", addr, "app_url", appURL, "redirect_url", redirectURL,
			"source_org_number", source, "allowed", len(emails))

		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
	}()

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return srv.Shutdown(shutdown)
}
