package server

import (
	"context"
	"crypto/rand"
	"encoding/gob"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/flyingunicorn/fortnox"
	"notvoid.se/splitta/backend/internal/api"
	"notvoid.se/splitta/backend/internal/store"
)

// What the sessions hold.
const (
	// While signing in or connecting, in s.signins: the state and PKCE verifier sent to Fortnox,
	// checked on the way back, and which of the two it is.
	keyState    = "oauth_state"
	keyVerifier = "oauth_verifier"
	keyStep     = "oauth_step"

	// Once signed in.
	keyUser       = "user"
	keyEmail      = "email"
	keySignedInAt = "signed_in_at"
	// The Fortnox database signed in to, which is the source company.
	keySourceDatabase = "source_database"
)

// The two ways back from Fortnox.
const (
	// stepPerson signs in: as the person, with only enough scope to say who they are and in
	// which company. Their token is let go at once.
	stepPerson = "person"
	// stepConnect authorises splitta as a company's service account, which splitta keeps and
	// works through.
	stepConnect = "connect"
)

// personScopes are all signing in asks for.
var personScopes = []string{"profile", "companyinformation"}

func init() {
	// scs stores values with gob, which has to know the concrete types.
	gob.Register(time.Time{})
}

func (s *Server) FortnoxLogin(ctx context.Context, _ api.FortnoxLoginRequestObject) (api.FortnoxLoginResponseObject, error) {
	return api.FortnoxLogin302Response{Headers: api.FortnoxLogin302ResponseHeaders{
		Location: s.authorise(ctx, stepPerson),
	}}, nil
}

func (s *Server) FortnoxConnect(ctx context.Context, _ api.FortnoxConnectRequestObject) (api.FortnoxConnectResponseObject, error) {
	if s.sessions.GetString(ctx, keyEmail) == "" {
		return api.FortnoxConnect302Response{Headers: api.FortnoxConnect302ResponseHeaders{
			Location: s.backTo("/", "sign_in_expired"),
		}}, nil
	}

	return api.FortnoxConnect302Response{Headers: api.FortnoxConnect302ResponseHeaders{
		Location: s.authorise(ctx, stepConnect),
	}}, nil
}

// authorise starts a step and returns where to send the browser for it.
func (s *Server) authorise(ctx context.Context, step string) string {
	state := rand.Text()
	verifier := oauth2.GenerateVerifier()

	s.signins.Put(ctx, keyState, state)
	s.signins.Put(ctx, keyVerifier, verifier)
	s.signins.Put(ctx, keyStep, step)

	o := s.config.Fortnox
	if step == stepPerson {
		o.AsUser = true
		o.Scopes = personScopes
	}

	return o.AuthCodeURL(state, verifier)
}

func (s *Server) FortnoxCallback(ctx context.Context, req api.FortnoxCallbackRequestObject) (api.FortnoxCallbackResponseObject, error) {
	wantState := s.signins.GetString(ctx, keyState)
	verifier := s.signins.GetString(ctx, keyVerifier)
	step := s.signins.GetString(ctx, keyStep)

	// Ended whatever comes of it: a state is good for one callback, so reloading it fails
	// cleanly.
	if err := s.signins.Destroy(ctx); err != nil {
		return nil, fmt.Errorf("end sign-in: %w", err)
	}

	page := "/"
	if step == stepConnect {
		page = "/companies"
	}

	back := func(reason string) (api.FortnoxCallbackResponseObject, error) {
		return api.FortnoxCallback302Response{Headers: api.FortnoxCallback302ResponseHeaders{Location: s.backTo(page, reason)}}, nil
	}

	p := req.Params

	switch {
	case wantState == "":
		// The callback was already used, or the browser never started here.
		return back("sign_in_expired")
	case value(p.State) != wantState:
		slog.WarnContext(ctx, "oauth state mismatch")

		return back("invalid_state")
	case value(p.Error) != "":
		// Fortnox's own reason is passed on: invalid_scope, say, is a setting on the integration
		// and worth seeing as it is.
		slog.WarnContext(ctx, "fortnox refused", "step", step,
			"error", value(p.Error), "description", value(p.ErrorDescription))

		return back(value(p.Error))
	case value(p.Code) == "":
		return back("no_code")
	}

	token, err := s.config.Fortnox.Exchange(ctx, value(p.Code), verifier)
	if err != nil {
		slog.ErrorContext(ctx, "fortnox exchange failed", "step", step, "err", err)

		return back("exchange_failed")
	}

	// Which company this is comes from Fortnox, not from anything in the request.
	client, err := fortnox.NewClient(fortnox.StaticToken(token.AccessToken), fortnox.Options{BaseURL: s.config.FortnoxAPIURL})
	if err != nil {
		return nil, err
	}

	info, err := client.CompanyInformation(ctx)
	if err != nil || info.OrganizationNumber == "" || info.DatabaseNumber == 0 {
		slog.ErrorContext(ctx, "reading company information failed", "err", err,
			"org_number", info.OrganizationNumber, "database_number", info.DatabaseNumber)
		s.revoke(ctx, token)

		return back("company_unavailable")
	}

	if step == stepPerson {
		return back(s.signIn(ctx, client, token, info))
	}

	return back(s.connect(ctx, token, info))
}

// signIn ends signing in as the person: it lets go of their token, and starts a session if
// they are allowed and signed in to the source company. It returns the reason if not.
func (s *Server) signIn(ctx context.Context, client *fortnox.Client, token *oauth2.Token, info fortnox.CompanyInformation) string {
	me, err := client.Me(ctx)

	// Nothing is done with the person's token, so it is not kept.
	s.revoke(ctx, token)

	if err != nil {
		slog.WarnContext(ctx, "reading the fortnox user failed", "err", err)

		return "person_unavailable"
	}

	email := strings.ToLower(strings.TrimSpace(me.Email))

	switch {
	case email == "" || !s.config.Allowed[email]:
		slog.WarnContext(ctx, "person not allowed", "user", me.Name, "email", email)

		return "person_not_allowed"
	case info.OrganizationNumber != s.config.SourceOrgNumber:
		slog.WarnContext(ctx, "signed in to another company than the source", "email", email,
			"company", info.Name, "org_number", info.OrganizationNumber)

		return "company_not_source"
	}

	// A new session ID for the signed-in session, so one handed out before sign-in is useless.
	if err := s.sessions.RenewToken(ctx); err != nil {
		slog.ErrorContext(ctx, "renewing the session failed", "err", err)

		return "session_failed"
	}

	s.sessions.Put(ctx, keyUser, me.Name)
	s.sessions.Put(ctx, keyEmail, email)
	s.sessions.Put(ctx, keySignedInAt, time.Now())
	s.sessions.Put(ctx, keySourceDatabase, info.DatabaseNumber)

	slog.InfoContext(ctx, "signed in", "user", me.Name, "email", email, "company", info.Name)

	return ""
}

// connect keeps the service account's token for its company. It returns the reason if not.
func (s *Server) connect(ctx context.Context, token *oauth2.Token, info fortnox.CompanyInformation) string {
	email := s.sessions.GetString(ctx, keyEmail)
	if email == "" {
		// Signed out while at Fortnox.
		s.revoke(ctx, token)

		return "sign_in_expired"
	}

	id, old, err := s.config.Store.Connect(ctx, s.sourceDatabase(ctx), store.Company{
		Name: info.Name, OrgNumber: info.OrganizationNumber, DatabaseNumber: info.DatabaseNumber,
		ConnectedAt: time.Now(), ConnectedBy: email,
	}, token)
	if err != nil {
		slog.ErrorContext(ctx, "keeping the company failed", "err", err)
		s.revoke(ctx, token)

		return "store_failed"
	}

	if old != nil {
		s.revoke(ctx, old)
	}

	slog.InfoContext(ctx, "company connected", "id", id, "company", info.Name, "org_number", info.OrganizationNumber,
		"database_number", info.DatabaseNumber, "by", email, "scopes_granted", token.Extra("scope"))

	return ""
}

// revoke ends a token splitta will not use. A failure is logged only: the token is dropped anyway.
func (s *Server) revoke(ctx context.Context, token *oauth2.Token) {
	if err := s.config.Fortnox.Revoke(ctx, token); err != nil {
		slog.WarnContext(ctx, "revoking the fortnox token failed", "err", err)
	}
}

func (s *Server) GetSession(ctx context.Context, _ api.GetSessionRequestObject) (api.GetSessionResponseObject, error) {
	email := s.sessions.GetString(ctx, keyEmail)
	if email == "" {
		return api.GetSession401JSONResponse{UnauthorizedJSONResponse: api.UnauthorizedJSONResponse{Error: "not signed in"}}, nil
	}

	return api.GetSession200JSONResponse{
		User:                 s.sessions.GetString(ctx, keyUser),
		Email:                email,
		SourceOrgNumber:      s.config.SourceOrgNumber,
		SourceDatabaseNumber: s.sessions.GetInt(ctx, keySourceDatabase),
		SignedInAt:           s.sessions.GetTime(ctx, keySignedInAt),
	}, nil
}

func (s *Server) DeleteSession(ctx context.Context, _ api.DeleteSessionRequestObject) (api.DeleteSessionResponseObject, error) {
	if err := s.sessions.Destroy(ctx); err != nil {
		return nil, fmt.Errorf("destroy session: %w", err)
	}

	return api.DeleteSession204Response{}, nil
}

// requireSession answers 401 to anything under /api/v1 but the session itself without a
// session, and signs out someone taken off the allowlist since they signed in, or signed in
// before the session kept which Fortnox database is the source.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		email := s.sessions.GetString(ctx, keyEmail)
		stale := email != "" && s.sessions.GetInt(ctx, keySourceDatabase) == 0

		if email != "" && (!s.config.Allowed[email] || stale) {
			slog.InfoContext(ctx, "signed out", "email", email, "allowed", s.config.Allowed[email], "stale", stale)

			if err := s.sessions.Destroy(ctx); err != nil {
				slog.ErrorContext(ctx, "signing out failed", "err", err)
				writeError(w, http.StatusInternalServerError, "internal error")

				return
			}
		}

		if strings.HasPrefix(r.URL.Path, "/api/v1/") && r.URL.Path != "/api/v1/session" &&
			s.sessions.GetString(ctx, keyEmail) == "" {
			writeError(w, http.StatusUnauthorized, "not signed in")

			return
		}

		next.ServeHTTP(w, r)
	})
}

// backTo is the frontend's page, with an error reason if there is one.
func (s *Server) backTo(page, reason string) string {
	target := s.config.AppURL + page
	if reason != "" {
		target += "?error=" + url.QueryEscape(reason)
	}

	return target
}

func value[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}

	return *p
}
