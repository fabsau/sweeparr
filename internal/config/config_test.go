package config

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadEnvMinimalBootstrapAndAutoDerivation(t *testing.T) {
	dir := t.TempDir()
	mkFile := filepath.Join(dir, "master.key")
	_ = os.WriteFile(mkFile, []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o600)

	t.Setenv("SWEEPARR_DATA_DIR", dir)
	t.Setenv("SWEEPARR_MASTER_KEY_FILE", mkFile)
	t.Setenv("SWEEPARR_MASTER_KEY", "")
	t.Setenv("SWEEPARR_PORT", "8443")
	t.Setenv("SWEEPARR_PUBLIC_URL", "https://sweeparr.example.com/")
	t.Setenv("SWEEPARR_TRUSTED_PROXIES", "10.0.0.0/8, 172.17.0.0/16")

	env, err := LoadEnv()
	if err != nil {
		t.Fatalf("LoadEnv failed: %v", err)
	}
	if env.DataDir != dir {
		t.Fatalf("expected DataDir %q, got %q", dir, env.DataDir)
	}
	if env.MasterKeySource != "secret_file" {
		t.Fatalf("expected MasterKeySource=secret_file, got %q", env.MasterKeySource)
	}
	if env.Port != "8443" {
		t.Fatalf("expected port 8443, got %q", env.Port)
	}
	if env.PublicURL != "https://sweeparr.example.com" {
		t.Fatalf("unexpected public_url: %q", env.PublicURL)
	}
	if env.DirectHTTP {
		t.Fatal("expected DirectHTTP=false for https public URL")
	}
	if env.RPID != "sweeparr.example.com" {
		t.Fatalf("expected rp_id auto-derived from public_url, got %q", env.RPID)
	}
	if len(env.RPOrigins) != 1 || env.RPOrigins[0] != "https://sweeparr.example.com" {
		t.Fatalf("expected rp_origins auto-derived from public_url, got %v", env.RPOrigins)
	}
	if len(env.TrustedProxies) != 2 {
		t.Fatalf("expected 2 trusted proxies, got %v", env.TrustedProxies)
	}
}

func TestLoadEnvLocalDefaultsAndDirectHTTP(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SWEEPARR_DATA_DIR", dir)
	t.Setenv("SWEEPARR_MASTER_KEY_FILE", "")
	t.Setenv("SWEEPARR_MASTER_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	t.Setenv("SWEEPARR_PORT", "")
	t.Setenv("SWEEPARR_PUBLIC_URL", "")
	t.Setenv("SWEEPARR_TRUSTED_PROXIES", "")

	env, err := LoadEnv()
	if err != nil {
		t.Fatalf("LoadEnv failed: %v", err)
	}
	if env.MasterKeySource != "env" {
		t.Fatalf("expected MasterKeySource=env, got %q", env.MasterKeySource)
	}
	if env.Port != "8080" || !env.DirectHTTP || env.RPID != "localhost" {
		t.Fatalf("unexpected defaults: port=%q directHTTP=%v rpid=%q", env.Port, env.DirectHTTP, env.RPID)
	}
	if len(env.RPOrigins) < 1 || env.RPOrigins[0] != "http://localhost:8080" {
		t.Fatalf("unexpected localhost origins: %v", env.RPOrigins)
	}
}

func TestSameEndpointOriginAndValidateIntegrationURL(t *testing.T) {
	if !SameEndpointOrigin("https://radarr.local:7878/api", "https://radarr.local:7878") {
		t.Fatal("expected identical origin with different path to match")
	}
	if !SameEndpointOrigin("http://radarr.local:80", "http://radarr.local") {
		t.Fatal("expected implicit http default port to match :80")
	}
	if SameEndpointOrigin("https://radarr.local:7878", "http://radarr.local:7878") {
		t.Fatal("scheme change must not share origin")
	}
	if SameEndpointOrigin("https://radarr.local:7878", "https://evil.example.com:7878") {
		t.Fatal("host change must not share origin")
	}
	if _, err := ValidateIntegrationURL("http://169.254.169.254/latest/meta-data"); err == nil {
		t.Fatal("cloud metadata URL must be rejected")
	}
	if u, err := ValidateIntegrationURL("http://127.0.0.1:7878/"); err != nil || u != "http://127.0.0.1:7878" {
		t.Fatalf("expected local container endpoint to be allowed, got %q %v", u, err)
	}
}

func TestInputSanitizationGuards(t *testing.T) {
	// Ports
	if p, err := ValidatePort("8443"); err != nil || p != "8443" {
		t.Fatalf("expected valid port 8443, got %q %v", p, err)
	}
	for _, bad := range []string{"0", "70000", "-1", "abc", "8080\r\n"} {
		if _, err := ValidatePort(bad); err == nil {
			t.Fatalf("expected port %q to be rejected", bad)
		}
	}

	// Secrets: reject embedded CRLF/NUL and oversized values
	if _, err := ValidateSecretValue("tok\r\nX-Injected: 1", "token"); err == nil {
		t.Fatalf("expected CRLF in secret to be rejected")
	}
	if _, err := ValidateSecretValue("tok\x00abc", "token"); err == nil {
		t.Fatalf("expected NUL in secret to be rejected")
	}
	if _, err := ValidateSecretValue(strings.Repeat("a", MaxSecretValueLen+1), "token"); err == nil {
		t.Fatalf("expected oversized secret to be rejected")
	}

	// Server IDs
	for _, bad := range []string{"../etc", "bad/id", "has space", "ctrl\nid", ""} {
		if err := ValidateServerID(bad); err == nil {
			t.Fatalf("expected server id %q to be rejected", bad)
		}
	}

	// URLs & Origins
	for _, bad := range []string{"javascript:alert(1)", "http://user:pass@host", "https://host\r\n"} {
		if _, err := ValidateHTTPURL(bad, false); err == nil {
			t.Fatalf("expected URL %q to be rejected", bad)
		}
	}
	if _, err := ValidateOrigin("https://example.com/path"); err == nil {
		t.Fatalf("expected origin with path to be rejected")
	}

	// Bounded regular file reader rejects directories and oversized files
	dir := t.TempDir()
	if _, err := ReadBoundedRegularFile(dir, 1024); err == nil {
		t.Fatalf("expected directory read to be rejected")
	}
	bigFile := filepath.Join(dir, "big.txt")
	_ = os.WriteFile(bigFile, make([]byte, 2048), 0o600)
	if _, err := ReadBoundedRegularFile(bigFile, 1024); err == nil {
		t.Fatalf("expected oversized file to be rejected")
	}

	// ScannerConfig handles NaN, Inf, unknown capabilities, and control chars
	cfg := DefaultScannerConfig()
	cfg.DriveBudgetGiB = math.NaN()
	cfg.DriveWindowHours = math.Inf(1)
	cfg.PausedUntil = math.NaN()
	cfg.EnabledLibraries = []string{"Movies\r\n", "", "Movies"}
	cfg.LibraryCapabilities = map[string][]string{
		"Movies\x00": {"loudness", "evil_cap", "loudness"},
	}
	clean := SanitizeScannerConfig(cfg)
	if math.IsNaN(clean.DriveBudgetGiB) || clean.DriveBudgetGiB != 450 {
		t.Fatalf("expected NaN DriveBudgetGiB reset to 450, got %v", clean.DriveBudgetGiB)
	}
	if math.IsInf(clean.DriveWindowHours, 0) || clean.DriveWindowHours != 24 {
		t.Fatalf("expected Inf DriveWindowHours reset to 24, got %v", clean.DriveWindowHours)
	}
	if len(clean.EnabledLibraries) != 1 || clean.EnabledLibraries[0] != "Movies" {
		t.Fatalf("expected sanitized deduped EnabledLibraries, got %v", clean.EnabledLibraries)
	}
	if caps := clean.LibraryCapabilities["Movies"]; len(caps) != 1 || caps[0] != "loudness" {
		t.Fatalf("expected allowlisted LibraryCapabilities, got %v", caps)
	}

	// DisplayPreferences sanitization
	prefs := SanitizeDisplayPreferences(DisplayPreferences{
		NumberLocale:    "de-DE",
		DateTimeLocale:  "en-GB",
		TimeFormat:      "invalid",
		DefaultPageSize: 5000,
	})
	if prefs.NumberLocale != "de-DE" || prefs.TimeFormat != "24h" || prefs.DefaultPageSize != 50 {
		t.Fatalf("unexpected sanitized display prefs: %+v", prefs)
	}
}

func TestServerNameID(t *testing.T) {
	for name, want := range map[string]string{"Main Plex": "main-plex", "MAIN_Plex": "main-plex", "Movies (4K)": "movies-4k", "Plex 02": "plex-02"} {
		got, err := ServerNameID(name)
		if err != nil || got != want {
			t.Fatalf("%q: %q %v", name, got, err)
		}
	}
	for _, name := range []string{"", "..", "///", "☃", "connection", "Plex\nServer", strings.Repeat("a", 65)} {
		if _, err := ServerNameID(name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}
