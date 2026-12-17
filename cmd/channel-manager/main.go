// Command channel-manager relays hotel PMS data from Push Hub to Juniper.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/arabiabeds/channel-manager/internal/admin"
	"github.com/arabiabeds/channel-manager/internal/config"
	"github.com/arabiabeds/channel-manager/internal/events"
	"github.com/arabiabeds/channel-manager/internal/httpin"
	"github.com/arabiabeds/channel-manager/internal/juniper"
	"github.com/arabiabeds/channel-manager/internal/kwentra/adapter"
	"github.com/arabiabeds/channel-manager/internal/onboard"
	"github.com/arabiabeds/channel-manager/internal/reader"
	"github.com/arabiabeds/channel-manager/internal/relay"
	"github.com/arabiabeds/channel-manager/internal/secrets"
	"github.com/arabiabeds/channel-manager/internal/stopsale"
	"github.com/arabiabeds/channel-manager/internal/store"
	"github.com/arabiabeds/channel-manager/web"
)

// Version is set at build time with -ldflags "-X main.Version=...".
var Version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "migrate":
		err = migrate()
	case "healthcheck":
		err = healthcheck()
	case "set-credentials":
		err = runSetCredentials()
	case "import-hotels":
		err = runImportHotels()
	case "juniper-hotel":
		err = runJuniperHotel()
	default:
		err = fmt.Errorf("unknown command %q (want serve, migrate, healthcheck, set-credentials, import-hotels or juniper-hotel)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "channel-manager:", err)
		os.Exit(1)
	}
}

func serve() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.MigrateOnStart {
		if err := store.Migrate(ctx, cfg.DatabaseURL); err != nil {
			return err
		}
	}
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	box, err := secrets.New(cfg.SecretsKey)
	if err != nil {
		return err
	}
	go reader.New(st, log).Run(ctx)
	go relay.New(st, box, map[string]relay.Source{"kwentra": adapter.New(cfg.KwentraBaseURL, st, box, nil)}, log).Run(ctx)
	go relay.NewOffWatch(st, log).Run(ctx)

	if cfg.StopSaleWrites {
		go stopsale.New(st, juniper.NewStopSale(cfg.JuniperDMURL, cfg.JuniperEmail, cfg.JuniperPass, nil), log).Run(ctx)
	} else {
		log.Info("stop sale writes are off; closures are recorded but not sent")
	}

	var hub http.Handler
	if cfg.HubToken != "" {
		sources := map[string]events.Source{"kwentra": adapter.Events{}}
		hub = events.Handler(st, sources, cfg.HubToken, log)
		go events.NewApplier(st, sources, log).Run(ctx)
	} else {
		log.Warn("HUB_TOKEN is not set; /hub/events is off")
	}

	var ui http.Handler
	if cfg.AdminPassword != "" {
		dist, err := fs.Sub(web.Dist, "dist")
		if err != nil {
			return err
		}
		ui = admin.Handler(st, cfg.AdminPassword, dist,
			admin.Info{Version: Version, StopSaleWrites: cfg.StopSaleWrites, HubEvents: hub != nil}, log)
	} else {
		log.Info("ADMIN_PASSWORD is not set; the admin interface is off")
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpin.NewWithAdmin(st, hub, ui),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", cfg.HTTPAddr, "version", Version)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return err
	}
	return nil
}

// migrate needs only DATABASE_URL, not the rest of the configuration.
func migrate() error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := store.Migrate(ctx, url); err != nil {
		return err
	}
	fmt.Println("migrations applied")
	return nil
}

type sealer interface {
	Seal(plaintext, aad []byte) ([]byte, error)
}

type credentialStore interface {
	SetHotelCredentials(ctx context.Context, hotelID int64, sealed []byte) error
}

// runSetCredentials wires setCredentials to the real config, box and store.
func runSetCredentials() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	box, err := secrets.New(cfg.SecretsKey)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := setCredentials(ctx, os.Args[2:], os.Stdin, box, st); err != nil {
		return err
	}
	fmt.Println("credentials stored for hotel", os.Args[2])
	return nil
}

// setCredentials seals the JSON object read from stdin and stores it for the
// hotel named in args. It never echoes the credentials.
func setCredentials(ctx context.Context, args []string, stdin io.Reader, box sealer, st credentialStore) error {
	const usage = "usage: channel-manager set-credentials <hotel-id>"
	if len(args) != 1 {
		return errors.New(usage)
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		return errors.New(usage)
	}
	const maxSize = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(stdin, maxSize+1))
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	if len(raw) > maxSize {
		return fmt.Errorf("credentials on stdin exceed %d bytes", maxSize)
	}
	raw = bytes.TrimSpace(raw)
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) == 0 {
		return errors.New("credentials on stdin must be a non-empty JSON object")
	}
	sealed, err := box.Seal(raw, store.CredentialsAAD(id))
	if err != nil {
		return err
	}
	return st.SetHotelCredentials(ctx, id, sealed)
}

// hotelImporter is the part of the store importHotels needs.
type hotelImporter interface {
	ImportHotels(ctx context.Context, hotels []store.ImportHotel, maps []store.ImportMap) (store.ImportResult, error)
}

// runImportHotels needs only DATABASE_URL, not the rest of the configuration.
func runImportHotels() error {
	if len(os.Args) != 3 {
		return errors.New(importUsage)
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	f, err := os.Open(os.Args[2])
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	st, err := store.Open(ctx, url)
	if err != nil {
		return err
	}
	defer st.Close()
	line, err := importHotels(ctx, os.Args[2:], f, st)
	if err != nil {
		return err
	}
	fmt.Println(line)
	return nil
}

const importUsage = "usage: channel-manager import-hotels <file.csv>"

// importHotels parses the CSV and writes it in one transaction. args is the
// arguments after the subcommand; the file named there is already open as r.
// It returns the summary line to print.
func importHotels(ctx context.Context, args []string, r io.Reader, st hotelImporter) (string, error) {
	if len(args) != 1 {
		return "", errors.New(importUsage)
	}
	hotels, maps, err := onboard.Parse(r)
	if err != nil {
		return "", err
	}
	res, err := st.ImportHotels(ctx, hotels, maps)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("hotels: %d created, %d updated; rooms: %d; boards: %d",
		res.HotelsCreated, res.HotelsUpdated, res.Rooms, res.Boards), nil
}

// healthcheck probes /healthz on loopback; distroless has no curl.
func healthcheck() error {
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	c := http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz returned %d", res.StatusCode)
	}
	return nil
}
