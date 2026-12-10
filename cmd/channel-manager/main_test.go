package main_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "channel-manager")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

type result struct {
	code   int
	output string
}

// run executes the binary with only the given environment (plus PATH/HOME).
func run(t *testing.T, bin string, env []string, args ...string) result {
	t.Helper()
	return runStdin(t, bin, env, "", args...)
}

// runStdin is run with the given text on stdin.
func runStdin(t *testing.T, bin string, env []string, stdin string, args ...string) result {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...)
	cmd.Stdin = strings.NewReader(stdin)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatalf("%v did not exit within 15s; output:\n%s", args, buf.String())
	}
	return result{cmd.ProcessState.ExitCode(), buf.String()}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return p
}

func TestBinary(t *testing.T) {
	bin := buildBinary(t)

	t.Run("healthcheck ok", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { _ = srv.Close() })
		port := l.Addr().(*net.TCPAddr).Port

		r := run(t, bin, []string{"HTTP_ADDR=:" + strconv.Itoa(port)}, "healthcheck")
		if r.code != 0 {
			t.Fatalf("exit %d; want 0; output:\n%s", r.code, r.output)
		}
	})

	t.Run("healthcheck non-200", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		})}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { _ = srv.Close() })
		port := l.Addr().(*net.TCPAddr).Port
		if r := run(t, bin, []string{"HTTP_ADDR=:" + strconv.Itoa(port)}, "healthcheck"); r.code == 0 {
			t.Fatal("exit 0 when /healthz answers 500")
		}
	})

	t.Run("healthcheck nothing listening", func(t *testing.T) {
		r := run(t, bin, []string{"HTTP_ADDR=:" + strconv.Itoa(freePort(t))}, "healthcheck")
		if r.code == 0 {
			t.Fatalf("exit 0 with nothing listening; output:\n%s", r.output)
		}
	})

	t.Run("unknown subcommand", func(t *testing.T) {
		r := run(t, bin, nil, "frobnicate")
		if r.code == 0 {
			t.Fatalf("exit 0 for unknown subcommand; output:\n%s", r.output)
		}
		if !strings.Contains(r.output, "set-credentials") {
			t.Errorf("unknown-command output does not mention set-credentials:\n%s", r.output)
		}
	})

	t.Run("set-credentials without environment", func(t *testing.T) {
		r := runStdin(t, bin, nil, `{"password":"x"}`, "set-credentials", "1")
		if r.code == 0 {
			t.Fatalf("exit 0 without DATABASE_URL and SECRETS_KEY; output:\n%s", r.output)
		}
	})

	t.Run("migrate without DATABASE_URL", func(t *testing.T) {
		r := run(t, bin, nil, "migrate")
		if r.code == 0 {
			t.Fatal("exit 0")
		}
		if !strings.Contains(r.output, "DATABASE_URL") {
			t.Fatalf("output does not name DATABASE_URL:\n%s", r.output)
		}
	})

	dbURL := "postgres://cmuser:db-password-s3cret@127.0.0.1:" + strconv.Itoa(freePort(t)) + "/cm?sslmode=disable"
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	shortKey := base64.StdEncoding.EncodeToString(b[:16])

	serveCases := []struct {
		name string
		env  []string
		hide []string
	}{
		{"serve without SECRETS_KEY", []string{"DATABASE_URL=" + dbURL}, []string{"db-password-s3cret"}},
		{"serve with invalid SECRETS_KEY", []string{"DATABASE_URL=" + dbURL, "SECRETS_KEY=" + shortKey}, []string{"db-password-s3cret", shortKey}},
	}
	for _, tc := range serveCases {
		t.Run(tc.name, func(t *testing.T) {
			env := append(tc.env, "HTTP_ADDR=127.0.0.1:"+strconv.Itoa(freePort(t)))
			r := run(t, bin, env, "serve")
			if r.code == 0 {
				t.Fatalf("exit 0; output:\n%s", r.output)
			}
			if !strings.Contains(r.output, "SECRETS_KEY") {
				t.Errorf("output does not name SECRETS_KEY:\n%s", r.output)
			}
			for _, s := range tc.hide {
				if strings.Contains(r.output, s) {
					t.Errorf("output leaks secret %q:\n%s", s, r.output)
				}
			}
		})
	}
}
