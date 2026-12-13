package events_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/store"
)

const hubToken = "hub-Token-7f3K-unique-0123456789"

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fakeReceiveStore struct {
	mu    sync.Mutex
	saved []store.InboundEvent
	err   error
}

func (f *fakeReceiveStore) SaveEvent(_ context.Context, ev store.InboundEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, ev)
	return f.err
}

func (f *fakeReceiveStore) calls() []store.InboundEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.InboundEvent(nil), f.saved...)
}

// fakeSource returns a fixed Envelope (or error) and a fixed Changes (or error).
type fakeSource struct {
	mu        sync.Mutex
	env       events.Envelope
	envErr    error
	changes   events.Changes
	chErr     error
	envBodies [][]byte
	chCalls   []chCall
}

type chCall struct{ body, settings []byte }

func (f *fakeSource) Envelope(body []byte) (events.Envelope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.envBodies = append(f.envBodies, append([]byte(nil), body...))
	return f.env, f.envErr
}

func (f *fakeSource) Changes(body, settings []byte) (events.Changes, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chCalls = append(f.chCalls, chCall{append([]byte(nil), body...), append([]byte(nil), settings...)})
	return f.changes, f.chErr
}

func (f *fakeSource) changesCalls() []chCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chCall(nil), f.chCalls...)
}

// readCounter is a request body that records whether it was read.
type readCounter struct {
	mu    sync.Mutex
	r     io.Reader
	reads int
}

func (c *readCounter) Read(p []byte) (int, error) {
	c.mu.Lock()
	c.reads++
	c.mu.Unlock()
	return c.r.Read(p)
}

func (c *readCounter) Close() error { return nil }

func (c *readCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// bodyMarker appears in every test body so leaks into the log are detectable.
const bodyMarker = "BODY-MARKER-q8Zr2"

var testBody = []byte(`{"event_id":"ev-1","note":"` + bodyMarker + `"}`)

type handlerEnv struct {
	st  *fakeReceiveStore
	src *fakeSource
	h   http.Handler
	log *syncBuf
}

// newHandler builds the handler with a known source "kwentra" and checks at
// the end of the test that the log never contains the token or the body.
func newHandler(t *testing.T) *handlerEnv {
	t.Helper()
	e := &handlerEnv{
		st: &fakeReceiveStore{},
		src: &fakeSource{env: events.Envelope{EventID: "ev-1", HotelRef: "1478", DataType: "availability",
			EventTime: time.Date(2026, 11, 23, 9, 42, 15, 4211000, time.UTC)}},
		log: &syncBuf{},
	}
	logger := slog.New(slog.NewTextHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.h = events.Handler(e.st, map[string]events.Source{"kwentra": e.src}, hubToken, logger)
	t.Cleanup(func() {
		out := e.log.String()
		if strings.Contains(out, hubToken) {
			t.Errorf("log contains the token:\n%s", out)
		}
		if strings.Contains(out, bodyMarker) {
			t.Errorf("log contains the body:\n%s", out)
		}
	})
	return e
}

func newReq(body io.Reader, auth, source, hubID string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/hub/events", body)
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	if source != "" {
		r.Header.Set("X-Hub-Source", source)
	}
	if hubID != "" {
		r.Header.Set("X-Hub-Event-Id", hubID)
	}
	return r
}

func serve(h http.Handler, r *http.Request) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code
}

func TestHandlerAuth(t *testing.T) {
	cases := []struct {
		name string
		auth string // "" = header absent
	}{
		{"missing", ""},
		{"wrong token", "Bearer wrong-token-0123456789abc"},
		{"token prefix", "Bearer " + hubToken[:len(hubToken)-1]},
		{"token with extra char", "Bearer " + hubToken + "x"},
		{"trailing space", "Bearer " + hubToken + " "},
		{"double space", "Bearer  " + hubToken},
		{"no scheme", hubToken},
		{"basic scheme", "Basic " + hubToken},
		{"token scheme", "Token " + hubToken},
		{"lowercase scheme", "bearer " + hubToken},
		{"scheme only", "Bearer "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newHandler(t)
			body := &readCounter{r: bytes.NewReader(testBody)}
			r := newReq(nil, tc.auth, "kwentra", "hub-1")
			r.Body = body
			if got := serve(e.h, r); got != http.StatusUnauthorized {
				t.Errorf("status = %d; want 401", got)
			}
			if n := len(e.st.calls()); n != 0 {
				t.Errorf("SaveEvent called %d times; want 0", n)
			}
			if n := body.count(); n != 0 {
				t.Errorf("body read %d times before auth was rejected; want 0", n)
			}
		})
	}
}

func TestHandlerBadRequests(t *testing.T) {
	t.Run("missing source", func(t *testing.T) {
		e := newHandler(t)
		if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "", "hub-1")); got != http.StatusBadRequest {
			t.Errorf("status = %d; want 400", got)
		}
		if n := len(e.st.calls()); n != 0 {
			t.Errorf("SaveEvent called %d times", n)
		}
	})
	t.Run("unknown source", func(t *testing.T) {
		e := newHandler(t)
		if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "other", "hub-1")); got != http.StatusBadRequest {
			t.Errorf("status = %d; want 400", got)
		}
		if n := len(e.st.calls()); n != 0 {
			t.Errorf("SaveEvent called %d times", n)
		}
	})
	t.Run("envelope error", func(t *testing.T) {
		e := newHandler(t)
		e.src.envErr = errors.New("not an event")
		if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "kwentra", "hub-1")); got != http.StatusBadRequest {
			t.Errorf("status = %d; want 400", got)
		}
		if n := len(e.st.calls()); n != 0 {
			t.Errorf("SaveEvent called %d times", n)
		}
	})
	t.Run("empty event id", func(t *testing.T) {
		e := newHandler(t)
		e.src.env.EventID = ""
		if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "kwentra", "hub-1")); got != http.StatusBadRequest {
			t.Errorf("status = %d; want 400", got)
		}
		if n := len(e.st.calls()); n != 0 {
			t.Errorf("SaveEvent called %d times", n)
		}
	})
}

func TestHandlerBodyLimit(t *testing.T) {
	const limit = 6 << 20
	t.Run("over 6 MiB", func(t *testing.T) {
		e := newHandler(t)
		big := bytes.Repeat([]byte("a"), limit+1)
		if got := serve(e.h, newReq(bytes.NewReader(big), "Bearer "+hubToken, "kwentra", "hub-1")); got != http.StatusRequestEntityTooLarge {
			t.Errorf("status = %d; want 413", got)
		}
		if n := len(e.st.calls()); n != 0 {
			t.Errorf("SaveEvent called %d times", n)
		}
	})
	t.Run("exactly 6 MiB", func(t *testing.T) {
		e := newHandler(t)
		exact := bytes.Repeat([]byte("a"), limit)
		if got := serve(e.h, newReq(bytes.NewReader(exact), "Bearer "+hubToken, "kwentra", "hub-1")); got != http.StatusOK {
			t.Errorf("status = %d; want 200 (6 MiB is not over the limit)", got)
		}
		if calls := e.st.calls(); len(calls) != 1 || len(calls[0].Body) != limit {
			t.Errorf("SaveEvent calls = %d; want 1 with the whole body", len(calls))
		}
	})
}

func TestHandlerSaves(t *testing.T) {
	e := newHandler(t)
	if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "kwentra", "hub-42")); got != http.StatusOK {
		t.Fatalf("status = %d; want 200", got)
	}
	sum := sha256.Sum256(testBody)
	want := store.InboundEvent{
		Source:         "kwentra",
		SourceEventID:  "ev-1",
		BodySHA256:     sum[:],
		HubEventID:     "hub-42",
		SourceHotelRef: "1478",
		DataType:       "availability",
		EventTime:      time.Date(2026, 11, 23, 9, 42, 15, 4211000, time.UTC),
		Body:           testBody,
	}
	calls := e.st.calls()
	if len(calls) != 1 {
		t.Fatalf("SaveEvent called %d times; want 1", len(calls))
	}
	got := calls[0]
	if !got.EventTime.Equal(want.EventTime) {
		t.Errorf("EventTime = %v; want %v", got.EventTime, want.EventTime)
	}
	got.EventTime, want.EventTime = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SaveEvent got\n%+v\nwant\n%+v", got, want)
	}
	if bodies := e.src.envBodies; len(bodies) != 1 || !bytes.Equal(bodies[0], testBody) {
		t.Errorf("Envelope got bodies %q; want the raw body once", bodies)
	}
}

func TestHandlerNoHubIDAndZeroTime(t *testing.T) {
	e := newHandler(t)
	e.src.env.EventTime = time.Time{}
	if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "kwentra", "")); got != http.StatusOK {
		t.Fatalf("status = %d; want 200", got)
	}
	calls := e.st.calls()
	if len(calls) != 1 {
		t.Fatalf("SaveEvent called %d times; want 1", len(calls))
	}
	if calls[0].HubEventID != "" {
		t.Errorf("HubEventID = %q; want empty", calls[0].HubEventID)
	}
	if !calls[0].EventTime.IsZero() {
		t.Errorf("EventTime = %v; want zero", calls[0].EventTime)
	}
}

func TestHandlerStoreError(t *testing.T) {
	e := newHandler(t)
	e.st.err = errors.New("db down")
	if got := serve(e.h, newReq(bytes.NewReader(testBody), "Bearer "+hubToken, "kwentra", "hub-1")); got != http.StatusInternalServerError {
		t.Fatalf("status = %d; want 500", got)
	}
}
