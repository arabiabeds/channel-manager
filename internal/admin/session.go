package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	cookieName    = "cm_session"
	sessionTTL    = 12 * time.Hour
	failWindow    = 15 * time.Minute
	maxFailures   = 5
	maxFailHosts  = 10000 // bound on remembered client addresses
	maxPostedBody = 4 << 10
)

// sessions holds the signed-in browsers in memory: a restart signs everyone
// out. Tokens are random and never logged.
type sessions struct {
	password [32]byte // sha256 of the admin password, for a constant-time compare

	mu       sync.Mutex
	tokens   map[string]time.Time // token -> expiry
	failures map[string][]time.Time
	now      func() time.Time
}

func newSessions(password string) *sessions {
	return &sessions{
		password: sha256.Sum256([]byte(password)),
		tokens:   map[string]time.Time{},
		failures: map[string][]time.Time{},
		now:      time.Now,
	}
}

// passwordOK compares in constant time; hashing first makes the length of
// the guess irrelevant too.
func (s *sessions) passwordOK(guess string) bool {
	g := sha256.Sum256([]byte(guess))
	return subtle.ConstantTimeCompare(g[:], s.password[:]) == 1
}

// limited reports whether host has used up its failed logins.
func (s *sessions) limited(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.recent(host)) >= maxFailures
}

// recent drops failures older than the window. s.mu is held.
func (s *sessions) recent(host string) []time.Time {
	cut := s.now().Add(-failWindow)
	f := s.failures[host]
	i := 0
	for i < len(f) && f[i].Before(cut) {
		i++
	}
	f = f[i:]
	if len(f) == 0 {
		delete(s.failures, host)
		return nil
	}
	s.failures[host] = f
	return f
}

func (s *sessions) fail(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.record(host)
}

// record adds one failure for host. s.mu is held.
func (s *sessions) record(host string) {
	if len(s.failures) >= maxFailHosts {
		for h := range s.failures {
			s.recent(h)
		}
	}
	s.failures[s.bucket(host)] = append(s.recent(s.bucket(host)), s.now())
}

// bucket is the key host is counted under. s.mu is held.
func (s *sessions) bucket(host string) string {
	if _, ok := s.failures[host]; !ok && len(s.failures) >= maxFailHosts {
		return "" // too many addresses: they share one budget
	}
	return host
}

// attempt counts a sign-in attempt as failed before the password is looked
// at, in the same critical section as the limit check, so that requests in
// flight together cannot all pass the check. A successful sign-in takes its
// count back with forgive.
func (s *sessions) attempt(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.recent(host)) >= maxFailures {
		return false
	}
	s.record(host)
	return true
}

// forgive removes the newest failure counted for host.
func (s *sessions) forgive(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	host = s.bucket(host)
	if f := s.failures[host]; len(f) > 1 {
		s.failures[host] = f[:len(f)-1]
	} else {
		delete(s.failures, host)
	}
}

func (s *sessions) create() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for t, exp := range s.tokens {
		if !now.Before(exp) {
			delete(s.tokens, t)
		}
	}
	s.tokens[tok] = now.Add(sessionTTL)
	return tok, nil
}

func (s *sessions) valid(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.tokens[tok]
	if ok && !s.now().Before(exp) {
		delete(s.tokens, tok)
		return false
	}
	return ok
}

func (s *sessions) drop(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, tok)
}

func sessionToken(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// isHTTPS is true when the request reached us, or the proxy in front of us,
// over TLS.
func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, tok string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: tok, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r),
	})
}

// clientHost is the peer address. X-Forwarded-For is not trusted: behind a
// proxy every client shares the proxy's budget, which only makes the limit
// stricter.
func clientHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
