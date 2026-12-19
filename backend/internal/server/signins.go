package server

import (
	"errors"
	"sync"
	"time"
)

// A sign-in in progress is kept apart from the signed-in session, in a store of its own with a
// short lifetime and a bound: anyone can start signing in, without a cookie and as often as they
// like, so what it costs to keep must not grow with how often they do. Full, it refuses new
// sign-ins until old ones expire, rather than filling the memory.
const (
	signInLifetime = 10 * time.Minute
	maxSignIns     = 10_000
)

var errTooManySignIns = errors.New("too many sign-ins in progress")

// signInStore is an scs.Store in memory that holds at most limit sessions.
type signInStore struct {
	limit int

	mu       sync.Mutex
	sessions map[string]signInData
}

type signInData struct {
	data   []byte
	expiry time.Time
}

func newSignInStore(limit int) *signInStore {
	return &signInStore{limit: limit, sessions: map[string]signInData{}}
}

func (s *signInStore) Find(token string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d, ok := s.sessions[token]
	if !ok || time.Now().After(d.expiry) {
		return nil, false, nil
	}

	return d.data, true, nil
}

func (s *signInStore) Commit(token string, b []byte, expiry time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.sessions[token]; !ok && len(s.sessions) >= s.limit {
		// Expired ones are let go only here, when there is no room: a sweep costs a pass over all.
		now := time.Now()
		for t, d := range s.sessions {
			if now.After(d.expiry) {
				delete(s.sessions, t)
			}
		}

		if len(s.sessions) >= s.limit {
			return errTooManySignIns
		}
	}

	s.sessions[token] = signInData{data: b, expiry: expiry}

	return nil
}

func (s *signInStore) Delete(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.sessions, token)

	return nil
}
