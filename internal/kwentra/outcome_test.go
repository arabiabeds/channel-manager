package kwentra_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/arabiabeds/channel-manager/internal/kwentra"
)

type call struct {
	name  string
	write bool
	do    func(context.Context, *kwentra.Client) error
}

var calls = []call{
	{"CreateProfile", true, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.CreateProfile(ctx, kwentra.Profile{FirstName: "Lina", LastName: "Haddad"})
		return err
	}},
	{"CreateReservation", true, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.CreateReservation(ctx, guideReservation())
		return err
	}},
	{"UpdateReservation", true, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.UpdateReservation(ctx, 15646, "2026-11-23T11:42:07.512339+04:00", guideReservation())
		return err
	}},
	{"Cancel", true, func(ctx context.Context, c *kwentra.Client) error {
		return c.Cancel(ctx, 15646, "guest cancelled")
	}},
	{"GetReservation", false, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.GetReservation(ctx, 15646)
		return err
	}},
	{"FindByVoucher", false, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.FindByVoucher(ctx, 7, "OTA-123456")
		return err
	}},
	{"Channels", false, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.Channels(ctx)
		return err
	}},
	{"RoomTypes", false, func(ctx context.Context, c *kwentra.Client) error {
		_, err := c.RoomTypes(ctx)
		return err
	}},
}

func TestUnknownOutcomes(t *testing.T) {
	failures := []struct {
		name    string
		handler func(w http.ResponseWriter, r request)
	}{
		{"500", func(w http.ResponseWriter, _ request) {
			reply(w, 500, `{"error": "Error happened while creating reservation"}`)
		}},
		{"502 html", func(w http.ResponseWriter, _ request) {
			w.WriteHeader(502)
			w.Write([]byte("<html>bad gateway</html>"))
		}},
		{"503 empty", func(w http.ResponseWriter, _ request) { w.WriteHeader(503) }},
		{"dropped connection", func(w http.ResponseWriter, _ request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}},
		{"truncated body", func(w http.ResponseWriter, _ request) {
			w.Header().Set("Content-Length", "500")
			w.WriteHeader(200)
			w.Write([]byte(`{"id":`))
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}},
		{"timeout", func(w http.ResponseWriter, _ request) { time.Sleep(400 * time.Millisecond) }},
	}
	for _, f := range failures {
		for _, cl := range calls {
			t.Run(f.name+"/"+cl.name, func(t *testing.T) {
				s := newServer(t, f.handler)
				c, err := kwentra.New(kwentra.Config{BaseURL: s.URL, TenantID: tenant, Username: username, Password: password,
					Tokens: validStore(), Timeout: 150 * time.Millisecond})
				if err != nil {
					t.Fatal(err)
				}
				err = cl.do(context.Background(), c)
				if cl.write {
					wantKind(t, err, kwentra.KindAmbiguous)
					if !errors.Is(err, kwentra.ErrAmbiguous) || errors.Is(err, kwentra.ErrRejected) || errors.Is(err, kwentra.ErrUnavailable) {
						t.Fatalf("sentinels wrong for %v", err)
					}
					if n := len(s.requests()); n != 1 {
						t.Fatalf("write sent %d times, want exactly 1", n)
					}
				} else {
					wantKind(t, err, kwentra.KindUnavailable)
					if !errors.Is(err, kwentra.ErrUnavailable) || errors.Is(err, kwentra.ErrAmbiguous) || errors.Is(err, kwentra.ErrRejected) {
						t.Fatalf("sentinels wrong for %v", err)
					}
				}
			})
		}
	}
}

func TestWriteToUnreachableHostIsAmbiguous(t *testing.T) {
	s := newServer(t, func(http.ResponseWriter, request) {})
	url := s.URL
	s.Close()
	for _, cl := range calls {
		err := cl.do(context.Background(), newClient(t, url, validStore()))
		if cl.write {
			wantKind(t, err, kwentra.KindAmbiguous)
		} else {
			wantKind(t, err, kwentra.KindUnavailable)
		}
	}
}

func TestTooManyRequestsIsUnavailable(t *testing.T) {
	for _, cl := range calls {
		t.Run(cl.name, func(t *testing.T) {
			s := newServer(t, func(w http.ResponseWriter, _ request) { reply(w, 429, `{"detail":"Request was throttled."}`) })
			err := cl.do(context.Background(), newClient(t, s.URL, validStore()))
			wantKind(t, err, kwentra.KindUnavailable)
			if !errors.Is(err, kwentra.ErrUnavailable) {
				t.Fatal("429 does not match ErrUnavailable")
			}
			if n := len(s.requests()); n != 1 {
				t.Fatalf("requests = %d", n)
			}
		})
	}
}

func TestCancelledContextSendsNothing(t *testing.T) {
	for _, store := range []*memStore{validStore(), {}} {
		for _, cl := range calls {
			s := okServer(t, okReservation)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			err := cl.do(ctx, newClient(t, s.URL, store))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: err = %v, want context.Canceled", cl.name, err)
			}
			var ke *kwentra.Error
			if errors.As(err, &ke) && ke.Kind == kwentra.KindAmbiguous {
				t.Fatalf("%s: nothing was sent but the outcome is ambiguous", cl.name)
			}
			if n := len(s.requests()); n != 0 {
				t.Fatalf("%s: %d requests sent with a cancelled context", cl.name, n)
			}
		}
	}
}

func TestUnreadableSuccessOfAWriteIsAmbiguous(t *testing.T) {
	for _, cl := range calls[:3] {
		s := okServer(t, `<html>ok</html>`)
		wantKind(t, cl.do(context.Background(), newClient(t, s.URL, validStore())), kwentra.KindAmbiguous)
	}
}

func TestContextDeadlineAfterSending(t *testing.T) {
	for _, cl := range calls {
		t.Run(cl.name, func(t *testing.T) {
			s := newServer(t, func(http.ResponseWriter, request) { time.Sleep(400 * time.Millisecond) })
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			err := cl.do(ctx, newClient(t, s.URL, validStore()))
			if cl.write {
				wantKind(t, err, kwentra.KindAmbiguous)
				if !errors.Is(err, kwentra.ErrAmbiguous) {
					t.Fatal("not ErrAmbiguous")
				}
			} else if !errors.Is(err, kwentra.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("read after deadline: %v", err)
			}
			if n := len(s.requests()); n != 1 {
				t.Fatalf("requests = %d, want 1", n)
			}
		})
	}
}
