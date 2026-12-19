package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/flyingunicorn/fortnox"
	"notvoid.se/splitta/backend/internal/store"
)

// errReconnect means a company's service account no longer works: its refresh token was refused,
// or the company is not connected. It is connected again from the companies page.
var errReconnect = errors.New("connect the company again")

// companyClient is a Fortnox client for the company's service account. Its token is read from
// the store on each request, and refreshed and saved when it has less than a minute left.
//
// Fortnox accepts a refresh token once, so a company's refreshes take turns under its lock: the
// second finds the token the first saved. That holds within this process only; two splitta
// servers on one database would race.
func (s *Server) companyClient(company int64) (*fortnox.Client, error) {
	lock := s.companyLock(company)

	accessToken := func(ctx context.Context) (string, error) {
		lock.Lock()
		defer lock.Unlock()

		token, err := s.config.Store.Token(ctx, company)
		if errors.Is(err, store.ErrNotFound) {
			return "", errReconnect
		}

		if err != nil {
			return "", err
		}

		if time.Until(token.Expiry) > time.Minute {
			return token.AccessToken, nil
		}

		fresh, err := s.config.Fortnox.Refresh(ctx, token)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errReconnect, err)
		}

		// The old refresh token is dead now: losing the new one would mean connecting again.
		if err := s.config.Store.SetToken(context.WithoutCancel(ctx), company, fresh); err != nil {
			return "", fmt.Errorf("saving the refreshed token: %w", err)
		}

		return fresh.AccessToken, nil
	}

	// Long enough for a slow page of a big list; a month's vouchers are many requests, each
	// bounded on its own.
	return fortnox.NewClient(accessToken, fortnox.Options{BaseURL: s.config.FortnoxAPIURL, Timeout: time.Minute})
}

func (s *Server) companyLock(company int64) *sync.Mutex {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	l, ok := s.refreshing[company]
	if !ok {
		l = &sync.Mutex{}
		s.refreshing[company] = l
	}

	return l
}

// sourceDatabase is the Fortnox database signed in to, which is the source company. What splitta
// keeps of companies, shares and invoicings is each source's own.
func (s *Server) sourceDatabase(ctx context.Context) int {
	return s.sessions.GetInt(ctx, keySourceDatabase)
}

// source is the source company, the Fortnox database signed in to, and a client for it. A
// problem with status 409 if it is not connected.
func (s *Server) source(ctx context.Context) (store.Company, *fortnox.Client, error) {
	database := s.sourceDatabase(ctx)

	companies, err := s.config.Store.Companies(ctx, database)
	if err != nil {
		return store.Company{}, nil, err
	}

	for _, c := range companies {
		// Disconnected under this source, its token may still serve another: not this one.
		if s.isSource(c, database) && c.Connected {
			client, err := s.companyClient(c.ID)
			return c, client, err
		}
	}

	return store.Company{}, nil, &problem{status: http.StatusConflict,
		message: fmt.Sprintf("the source company (%s, Fortnox database %d) is not connected", s.config.SourceOrgNumber, database)}
}

// isSource is whether c is the source company when signed in to the Fortnox database. Fortnox can
// have more than one company with the source's organisation number, a test company and the real
// one, so the organisation number alone does not say.
func (s *Server) isSource(c store.Company, database int) bool {
	return c.OrgNumber == s.config.SourceOrgNumber && c.DatabaseNumber == database
}

// fortnoxProblem is what the client is told when reading Fortnox failed: 409 when the company
// has to be connected again, 502 with Fortnox's answer otherwise.
func fortnoxProblem(company store.Company, err error) error {
	if errors.Is(err, errReconnect) {
		return &problem{status: http.StatusConflict,
			message: fmt.Sprintf("%s's authorisation no longer works: connect it again", company.Name)}
	}

	if errors.Is(err, context.Canceled) {
		return err
	}

	return &problem{status: http.StatusBadGateway, message: fmt.Sprintf("%s: %v", company.Name, err)}
}
