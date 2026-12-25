package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fabsau/sweeparr"
	"github.com/fabsau/sweeparr/internal/api"
	"github.com/fabsau/sweeparr/internal/auth"
	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/crypto"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/demo"
	"github.com/fabsau/sweeparr/internal/engine"
	"github.com/fabsau/sweeparr/internal/media"
	"github.com/fabsau/sweeparr/internal/version"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "run HTTP healthcheck against local server and exit")
	rotateMasterKey := flag.Bool("rotate-master-key", false, "re-encrypt stored secrets from SWEEPARR_OLD_MASTER_KEY[_FILE] to active SWEEPARR_MASTER_KEY[_FILE]")
	showVersion := flag.Bool("version", false, "print Sweeparr version and exit")
	demoMode := flag.Bool("demo", false, "start an isolated demo with sample data")
	flag.Parse()
	if *showVersion {
		fmt.Printf("sweeparr %s (%s)\n", version.Clean(version.Version), version.Commit)
		os.Exit(0)
	}
	if *healthcheck {
		port := os.Getenv("SWEEPARR_PORT")
		if port == "" {
			port = "8080"
		}
		client := &http.Client{Timeout: 3 * time.Second}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil) //nolint:gosec // local loopback healthcheck against configured SWEEPARR_PORT
		if err != nil {
			os.Exit(1)
		}
		resp, err := client.Do(req) //nolint:gosec // local loopback healthcheck against configured SWEEPARR_PORT
		if err != nil {
			os.Exit(1)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}

	var env config.EnvConfig
	var err error
	if *demoMode || strings.EqualFold(os.Getenv("SWEEPARR_DEMO_MODE"), "true") || os.Getenv("SWEEPARR_DEMO_MODE") == "1" {
		env, err = demo.Config()
	} else {
		env, err = config.LoadEnv()
	}
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}
	config.ConfigureLogger(env.LogLevel, env.LogFormat)

	if err := dropPrivilegesIfConfigured(env.DataDir); err != nil {
		slog.Error("failed to switch process user/group", "error", err)
		os.Exit(1)
	}

	if *rotateMasterKey {
		if err := runRotateMasterKey(env); err != nil {
			slog.Error("master key rotation failed", "error", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	slog.Info("sweeparr starting",
		"version", version.Clean(version.Version),
		"commit", version.Commit,
		"uid", os.Getuid(),
		"gid", os.Getgid(),
		"port", env.Port,
		"data_dir", env.DataDir,
		"master_key_source", env.MasterKeySource,
		"public_url", env.PublicURL,
		"direct_http", env.DirectHTTP,
		"rp_id", env.RPID,
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	for ctx.Err() == nil {
		if env.DemoMode {
			env.DemoResetAt = time.Now().Add(demo.ResetInterval)
		}
		runServer(ctx, env)
	}
}

func runRotateMasterKey(env config.EnvConfig) error {
	if env.DemoMode {
		return fmt.Errorf("cannot rotate master key in demo mode")
	}
	oldKey, oldSrc, err := config.ParseMasterKeyEnv("SWEEPARR_OLD_MASTER_KEY")
	if err != nil {
		return err
	}
	if oldSrc == "none" {
		return fmt.Errorf("SWEEPARR_OLD_MASTER_KEY or SWEEPARR_OLD_MASTER_KEY_FILE is required")
	}
	dbPath := filepath.Join(env.DataDir, "sweeparr.db")
	database, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer database.Close()

	reencrypted := 0
	servers, err := database.ListServers()
	if err != nil {
		return err
	}
	for _, s := range servers {
		if s.TokenEnc != "" {
			aad := "server:" + s.ID + ":token"
			plain, err := crypto.DecryptSecret(oldKey, crypto.DomainPlex, aad, s.TokenEnc)
			if err != nil {
				return fmt.Errorf("decrypt Plex token for %s: %w", s.ID, err)
			}
			enc, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainPlex, aad, plain)
			if err != nil {
				return err
			}
			s.TokenEnc = enc
			if err := database.UpsertServer(s); err != nil {
				return err
			}
			reencrypted++
		}
		for _, spec := range []struct {
			key    string
			domain string
			aad    string
		}{
			{"arr_settings:" + s.ID, crypto.DomainArr, "server:" + s.ID + ":arr_settings"},
			{"transfer_tuning:" + s.ID, crypto.DomainTransfers, "server:" + s.ID + ":transfer_tuning"},
		} {
			raw := database.GetAppSetting(spec.key)
			if raw == "" {
				continue
			}
			plain, err := crypto.DecryptSecret(oldKey, spec.domain, spec.aad, raw)
			if err != nil {
				return fmt.Errorf("decrypt %s: %w", spec.key, err)
			}
			enc, err := crypto.EncryptSecret(env.MasterKey, spec.domain, spec.aad, plain)
			if err != nil {
				return err
			}
			if err := database.SetAppSetting(spec.key, enc); err != nil {
				return err
			}
			reencrypted++
		}
	}

	if rawOIDC := database.GetAppSetting("oidc_config"); rawOIDC != "" {
		var stored struct {
			ClientSecretEnc string `json:"client_secret_enc"`
		}
		if json.Unmarshal([]byte(rawOIDC), &stored) == nil && stored.ClientSecretEnc != "" {
			aad := "app:oidc:client_secret"
			plain, err := crypto.DecryptSecret(oldKey, crypto.DomainOIDC, aad, stored.ClientSecretEnc)
			if err != nil {
				return fmt.Errorf("decrypt OIDC secret: %w", err)
			}
			enc, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainOIDC, aad, plain)
			if err != nil {
				return err
			}
			var full map[string]any
			if json.Unmarshal([]byte(rawOIDC), &full) == nil {
				full["client_secret_enc"] = enc
				if b, err := json.Marshal(full); err == nil {
					if err := database.SetAppSetting("oidc_config", string(b)); err != nil {
						return err
					}
					reencrypted++
				}
			}
		}
	}

	users, err := database.ListUsers()
	if err != nil {
		return err
	}
	for _, u := range users {
		mfas, err := database.ListUserMFA(u.ID)
		if err != nil {
			return err
		}
		aad := "user:" + u.ID + ":totp"
		for _, m := range mfas {
			if m.SecretEnc == "" {
				continue
			}
			plain, err := crypto.DecryptSecret(oldKey, crypto.DomainTOTP, aad, m.SecretEnc)
			if err != nil {
				return fmt.Errorf("decrypt TOTP secret for %s: %w", u.ID, err)
			}
			enc, err := crypto.EncryptSecret(env.MasterKey, crypto.DomainTOTP, aad, plain)
			if err != nil {
				return err
			}
			if err := database.UpdateUserMFASecret(m.ID, u.ID, enc); err != nil {
				return err
			}
			reencrypted++
		}
	}

	slog.Info("master key rotation completed", "reencrypted_records", reencrypted, "new_key_source", env.MasterKeySource)
	return nil
}

func runServer(ctx context.Context, env config.EnvConfig) {
	serverContext, cancelServer := context.WithCancel(ctx)
	defer cancelServer()
	resetRequested := make(chan struct{}, 1)
	if env.DemoMode {
		env.DemoReset = func() {
			select {
			case resetRequested <- struct{}{}:
			default:
			}
		}
	}

	databasePath := filepath.Join(env.DataDir, "sweeparr.db")
	if env.DemoMode {
		databasePath = ":memory:"
	}
	database, err := db.Open(databasePath)
	if err != nil {
		slog.Error("failed to open sqlite database", "error", err)
		os.Exit(1)
	}
	defer database.Close()
	config.SetDebugLogging(env.LogLevel, database.GetAppSetting("debug_logging") == "true")

	authSvc, err := auth.NewService(database, env) //nolint:contextcheck // startup OIDC discovery uses its own bounded timeout
	if err != nil {
		slog.Error("failed to initialize auth service", "error", err)
		os.Exit(1)
	}

	var adapterFactory engine.AdapterFactory
	if env.DemoMode {
		adapter, err := demo.Seed(database, env)
		if err != nil {
			slog.Error("failed to initialize demo catalog", "error", err)
			os.Exit(1)
		}
		adapterFactory = func(db.ServerRecord, string) media.Adapter { return adapter }
	}
	mgr, err := engine.NewManager(database, env, adapterFactory)
	if err != nil {
		slog.Error("failed to initialize engine manager", "error", err)
		os.Exit(1)
	}
	mgr.StartAll()
	defer mgr.StopAll()

	srv := &http.Server{
		Addr:              ":" + env.Port,
		Handler:           api.NewRouter(database, authSvc, mgr, sweeparr.WebDistFS()),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return serverContext },
	}

	go func() {
		slog.Info("http server listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("http server terminated", "error", err)
			os.Exit(1)
		}
	}()

	if env.DemoMode {
		reset := time.NewTimer(time.Until(env.DemoResetAt))
		defer reset.Stop()
		select {
		case <-ctx.Done():
		case <-reset.C:
		case <-resetRequested:
			slog.Info("resetting the isolated demo")
		}
	} else {
		<-ctx.Done()
	}

	cancelServer()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil { //nolint:contextcheck // intentional detached graceful-shutdown timeout after parent ctx cancellation
		_ = srv.Close()
	}
}
