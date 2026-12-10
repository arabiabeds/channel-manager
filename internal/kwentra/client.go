package kwentra

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// ProdBaseURL is Kwentra's production host.
const ProdBaseURL = "https://manage.kwentra.com"

// DefaultTimeout bounds every call when Config.HTTPClient is nil.
const DefaultTimeout = 30 * time.Second

const (
	maxBody   = 4 << 20
	userAgent = "channel-manager"
)

// Tokens is the access/refresh pair of an integration user.
type Tokens struct{ Access, Refresh string }

// TokenStore persists the one token pair of an integration user. The caller
// implements it (e.g. a DB row under a row lock) because refresh tokens rotate:
// two workers refreshing with the same refresh token would invalidate one of them.
type TokenStore interface {
	Load(ctx context.Context) (Tokens, error)
	// Replace holds an exclusive lock on the pair, calls fn with the pair as
	// currently stored, stores what fn returns and returns it. If fn errors
	// nothing is stored.
	Replace(ctx context.Context, fn func(current Tokens) (Tokens, error)) (Tokens, error)
}

// Config is one hotel (tenant) and its integration user.
type Config struct {
	BaseURL    string        // "" = ProdBaseURL
	TenantID   int64         // required, > 0: one Client is one hotel
	Username   string        // required
	Password   string        // required
	Tokens     TokenStore    // required
	Timeout    time.Duration // 0 = DefaultTimeout, used when HTTPClient is nil
	HTTPClient *http.Client  // optional
}

// Client calls one Kwentra hotel. It is safe for concurrent use.
type Client struct {
	http     *http.Client
	base     string
	tenant   int64
	username string
	password string
	store    TokenStore
}

// New builds a Client.
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = ProdBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("kwentra: Config.BaseURL must be an http(s) URL")
	}
	if cfg.TenantID <= 0 {
		return nil, errors.New("kwentra: Config.TenantID is required")
	}
	if cfg.Username == "" || cfg.Password == "" {
		return nil, errors.New("kwentra: Config.Username and Config.Password are required")
	}
	if cfg.Tokens == nil {
		return nil, errors.New("kwentra: Config.Tokens is required")
	}
	var hc http.Client
	if cfg.HTTPClient != nil {
		hc = *cfg.HTTPClient // a copy: the caller's client is never changed
	} else {
		hc.Timeout = cfg.Timeout
		if hc.Timeout <= 0 {
			hc.Timeout = DefaultTimeout
		}
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{http: &hc, base: base, tenant: cfg.TenantID, username: cfg.Username, password: cfg.Password, store: cfg.Tokens}, nil
}

// authState is the per-call budget: one password attempt.
type authState struct{ passwordTried bool }

// do runs one API call with the bearer protocol: obtain a pair if there is
// none, on 401 refresh and retry exactly once.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any, write bool) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, invalid("request cannot be encoded: %v", err)
		}
	}
	tok, err := c.store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("kwentra: load tokens: %w", err)
	}
	st := &authState{}
	if tok.Access == "" {
		if tok, err = c.renew(ctx, "", st); err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		status, resp, err := c.send(ctx, method, path, q, payload, tok.Access, write)
		if err != nil {
			return nil, err
		}
		if status != http.StatusUnauthorized {
			return finish(status, resp, write)
		}
		if attempt == 1 {
			return nil, httpError(KindAuth, status, resp)
		}
		if tok, err = c.renew(ctx, tok.Access, st); err != nil {
			return nil, err
		}
	}
}

// renew is the refresh procedure, under the store's lock. failed is the
// access token that was just refused ("" when there was none).
func (c *Client) renew(ctx context.Context, failed string, st *authState) (Tokens, error) {
	return c.store.Replace(ctx, func(cur Tokens) (Tokens, error) {
		if cur.Access != "" && cur.Access != failed {
			return cur, nil // another worker already refreshed
		}
		if cur.Refresh != "" {
			t, err := c.tokenCall(ctx, "/api/token/refresh/", map[string]string{"refresh": cur.Refresh})
			if err == nil {
				return t, nil
			}
			var e *Error
			if !errors.As(err, &e) || e.Status != http.StatusUnauthorized {
				return Tokens{}, err
			}
		}
		if st.passwordTried {
			return Tokens{}, &Error{Kind: KindAuth, Status: http.StatusUnauthorized, Message: "credentials already tried in this call"}
		}
		st.passwordTried = true
		return c.tokenCall(ctx, "/api/token/", map[string]string{"username": c.username, "password": c.password})
	})
}

// tokenCall posts to a token endpoint and decodes the pair.
func (c *Client) tokenCall(ctx context.Context, path string, body map[string]string) (Tokens, error) {
	payload, _ := json.Marshal(body)
	status, resp, err := c.send(ctx, http.MethodPost, path, nil, payload, "", false)
	if err != nil {
		return Tokens{}, err
	}
	switch status {
	case http.StatusUnauthorized:
		return Tokens{}, httpError(KindAuth, status, resp)
	case http.StatusForbidden:
		return Tokens{}, httpError(KindPasswordExpired, status, resp)
	}
	out, err := finish(status, resp, false)
	if err != nil {
		return Tokens{}, err
	}
	var t struct{ Access, Refresh string }
	if json.Unmarshal(out, &t) != nil || t.Access == "" || t.Refresh == "" {
		return Tokens{}, &Error{Kind: KindUnavailable, Status: status, Message: "token answer is not a token pair"}
	}
	return Tokens{Access: t.Access, Refresh: t.Refresh}, nil
}

// send performs one HTTP exchange and returns the status and the (limited)
// body. A returned error is already classified.
func (c *Client) send(ctx context.Context, method, path string, q url.Values, payload []byte, bearer string, write bool) (int, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err // nothing sent
	}
	v := url.Values{}
	for k, vals := range q {
		v[k] = vals
	}
	v.Set("tenant_id", fmt.Sprint(c.tenant))
	u := c.base + path + "?" + v.Encode() // keys are query-escaped: filter%7Bx%7D, include%5B%5D

	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, invalid("request cannot be built")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	// The transport calls WroteRequest from its own goroutine.
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { sent.Store(true) },
	}))

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, transportError(ctx, err, sent.Load(), write)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, transportError(ctx, err, true, write)
	}
	return resp.StatusCode, b, nil
}

// transportError: a context error with nothing sent is returned as is; once
// a write was sent its outcome is unknown.
func transportError(ctx context.Context, err error, sent, write bool) error {
	if ctx.Err() != nil && !sent {
		return ctx.Err()
	}
	kind := KindUnavailable
	if write {
		kind = KindAmbiguous
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // drop the URL
	}
	return &Error{Kind: kind, Message: err.Error(), cause: err}
}

// finish turns a status into the body or a classified Error.
func finish(status int, body []byte, write bool) ([]byte, error) {
	switch {
	case status >= 200 && status < 300:
		return body, nil
	case status >= 300 && status < 400:
		return nil, &Error{Kind: KindWrongTenant, Status: status, Message: "redirect not followed: tenant_id is not a hotel of this user"}
	case status == http.StatusBadRequest:
		return nil, badRequest(body)
	case status == http.StatusForbidden:
		e := httpError(KindForbidden, status, body)
		if strings.Contains(strings.ToLower(string(body)), networkBlocked) {
			e.Kind = KindNetworkBlocked
		}
		return nil, e
	case status == http.StatusNotFound:
		return nil, httpError(KindNotFound, status, body)
	case status == http.StatusTooManyRequests:
		return nil, httpError(KindUnavailable, status, body)
	case status >= 500:
		if write {
			return nil, httpError(KindAmbiguous, status, body)
		}
		return nil, httpError(KindUnavailable, status, body)
	}
	return nil, httpError(KindRejected, status, body)
}
