package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var AllCapabilities = []string{
	"loudness", "voice", "chapters", "intro", "credits", "ads", "previews", "deep_analysis", "sonic",
}

var AllTriggers = []string{
	"analyze", "loudness", "chapters", "intros", "ads",
}

// EnvConfig holds minimal process bootstrap and network perimeter settings.
// All integration connections, secrets, authentication policies, and automation
// rules are stored encrypted in SQLite and managed through the web GUI.
type EnvConfig struct {
	DemoMode        bool
	DemoResetAt     time.Time
	DemoReset       func()
	DataDir         string
	Port            string
	LogLevel        string
	LogFormat       string
	PublicURL       string
	DirectHTTP      bool
	TrustedProxies  []netip.Prefix
	RPID            string
	RPDisplayName   string
	RPOrigins       []string
	SessionTTL      time.Duration
	MasterKey       [32]byte
	MasterKeySource string // "secret_file" | "env" | "data_dir_file" | "ephemeral"
}

var runtimeLogLevel slog.LevelVar

// ConfigureLogger initializes the global log/slog logger from EnvConfig.
func ConfigureLogger(levelStr, formatStr string) *slog.Logger {
	SetDebugLogging(levelStr, false)
	opts := &slog.HandlerOptions{Level: &runtimeLogLevel}
	var handler slog.Handler
	if strings.EqualFold(strings.TrimSpace(formatStr), "text") {
		handler = slog.NewTextHandler(os.Stdout, opts)
	} else {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	}
	logger := slog.New(handler)
	slog.SetDefault(logger)
	return logger
}

func SetDebugLogging(levelStr string, enabled bool) {
	var lvl slog.Level
	switch strings.ToUpper(strings.TrimSpace(levelStr)) {
	case "DEBUG":
		lvl = slog.LevelDebug
	case "WARN", "WARNING":
		lvl = slog.LevelWarn
	case "ERROR":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	if enabled {
		lvl = slog.LevelDebug
	}
	runtimeLogLevel.Set(lvl)
}

func DebugLoggingEnabled() bool {
	return runtimeLogLevel.Level() == slog.LevelDebug
}

func deriveRPFromPublicURL(raw string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", ""
	}
	rpID, err := SanitizeHost(u.Hostname())
	if err != nil {
		return "", ""
	}
	origin, err := ValidateOrigin(u.Scheme + "://" + u.Host)
	if err != nil {
		return rpID, ""
	}
	return rpID, origin
}

// SameEndpointOrigin reports whether two HTTP(S) URLs share the same scheme,
// lowercase hostname, and effective port (treating default ports 80/443 explicitly).
func SameEndpointOrigin(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return false
	}
	schemeA, schemeB := strings.ToLower(ua.Scheme), strings.ToLower(ub.Scheme)
	if (schemeA != "http" && schemeA != "https") || schemeA != schemeB {
		return false
	}
	hostA, hostB := strings.ToLower(ua.Hostname()), strings.ToLower(ub.Hostname())
	if hostA == "" || hostA != hostB {
		return false
	}
	portOf := func(u *url.URL, scheme string) string {
		if p := u.Port(); p != "" {
			return p
		}
		if scheme == "https" {
			return "443"
		}
		return "80"
	}
	return portOf(ua, schemeA) == portOf(ub, schemeB)
}

// LoadEnv loads the minimal container bootstrap configuration:
//   - SWEEPARR_DATA_DIR (default "/data")
//   - SWEEPARR_MASTER_KEY_FILE / SWEEPARR_MASTER_KEY (fallback "<DataDir>/.master.key")
//   - SWEEPARR_PORT (default "8080")
//   - SWEEPARR_PUBLIC_URL (optional; auto-derives WebAuthn RP ID, origins, and HTTPS mode)
//   - SWEEPARR_TRUSTED_PROXIES (optional comma-separated IPs/CIDRs)
func LoadEnv() (EnvConfig, error) {
	dataDirRaw := strings.TrimSpace(os.Getenv("SWEEPARR_DATA_DIR"))
	if dataDirRaw == "" {
		dataDirRaw = "/data"
	}
	dataDir, err := ValidateSafePath(dataDirRaw)
	if err != nil {
		return EnvConfig{}, fmt.Errorf("invalid SWEEPARR_DATA_DIR: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return EnvConfig{}, fmt.Errorf("create data dir %s: %w", dataDir, err)
	}
	port, err := ValidatePort(strings.TrimSpace(os.Getenv("SWEEPARR_PORT")))
	if err != nil {
		return EnvConfig{}, fmt.Errorf("invalid SWEEPARR_PORT: %w", err)
	}

	publicURL := ""
	if rawPub := strings.TrimSpace(os.Getenv("SWEEPARR_PUBLIC_URL")); rawPub != "" {
		cleanPub, pErr := ValidateHTTPURL(rawPub, false)
		if pErr != nil {
			return EnvConfig{}, fmt.Errorf("invalid SWEEPARR_PUBLIC_URL: %w", pErr)
		}
		publicURL = cleanPub
	}

	trustedProxies, proxyErr := ParseTrustedProxies(splitCSV(os.Getenv("SWEEPARR_TRUSTED_PROXIES")))
	if proxyErr != nil {
		return EnvConfig{}, fmt.Errorf("SWEEPARR_TRUSTED_PROXIES: %w", proxyErr)
	}

	masterKey, keySource, err := loadOrCreateMasterKey(dataDir)
	if err != nil {
		return EnvConfig{}, err
	}

	isHTTPS := strings.HasPrefix(strings.ToLower(publicURL), "https://")
	directHTTP := len(trustedProxies) == 0 && !isHTTPS
	if isHTTPS && len(trustedProxies) == 0 {
		slog.Warn("SWEEPARR_PUBLIC_URL uses https:// without SWEEPARR_TRUSTED_PROXIES; forwarded client IPs and X-Forwarded-Proto headers will be ignored")
	}

	derivedRPID, derivedOrigin := deriveRPFromPublicURL(publicURL)
	rpID := "localhost"
	if derivedRPID != "" {
		rpID = derivedRPID
	}
	var rpOrigins []string
	if derivedOrigin != "" {
		rpOrigins = []string{derivedOrigin}
	} else {
		rpOrigins = []string{"http://localhost:" + port, "http://localhost:5173"}
	}

	return EnvConfig{
		DataDir:         dataDir,
		Port:            port,
		LogLevel:        "INFO",
		LogFormat:       "json",
		PublicURL:       publicURL,
		DirectHTTP:      directHTTP,
		TrustedProxies:  trustedProxies,
		RPID:            rpID,
		RPDisplayName:   "Sweeparr",
		RPOrigins:       rpOrigins,
		SessionTTL:      168 * time.Hour,
		MasterKey:       masterKey,
		MasterKeySource: keySource,
	}, nil
}

// ParseMasterKeyEnv parses a 64-char hex master key from <envName>_FILE or <envName>.
func ParseMasterKeyEnv(envName string) ([32]byte, string, error) {
	var key [32]byte
	raw, source := ReadSecretEnvWithSource(envName)
	if raw == "" {
		return key, "none", nil
	}
	b, err := hex.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(b) != 32 {
		return key, source, fmt.Errorf("%s must be 64 hex chars (32 bytes)", envName)
	}
	copy(key[:], b)
	return key, source, nil
}

func loadOrCreateMasterKey(dataDir string) ([32]byte, string, error) {
	key, source, err := ParseMasterKeyEnv("SWEEPARR_MASTER_KEY")
	if err != nil {
		return key, source, err
	}
	if source != "none" {
		return key, source, nil
	}
	keyPath := filepath.Join(dataDir, ".master.key")
	if data, err := os.ReadFile(keyPath); err == nil {
		b, decErr := hex.DecodeString(strings.TrimSpace(string(data)))
		if decErr == nil && len(b) == 32 {
			copy(key[:], b)
			return key, "data_dir_file", nil
		}
	}
	if _, err := rand.Read(key[:]); err != nil {
		return key, "data_dir_file", fmt.Errorf("generate master key: %w", err)
	}
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key[:])+"\n"), 0o600); err != nil {
		return key, "data_dir_file", fmt.Errorf("persist master key: %w", err)
	}
	return key, "data_dir_file", nil
}

func splitCSV(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ReadSecretEnvWithSource reads a secret from <NAME>_FILE (Docker secret) first, then falls back to <NAME>.
func ReadSecretEnvWithSource(name string) (value string, source string) {
	if filePath := strings.TrimSpace(os.Getenv(name + "_FILE")); filePath != "" {
		if b, err := ReadBoundedRegularFile(filePath, MaxSecretFileBytes); err == nil {
			if val, vErr := ValidateSecretValue(string(b), name+"_FILE"); vErr == nil {
				return val, "secret_file"
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv(name)); raw != "" {
		if val, vErr := ValidateSecretValue(raw, name); vErr == nil {
			return val, "env"
		}
	}
	return "", "none"
}

// IsBlockedPlexIP rejects local process, service discovery, and metadata endpoints.
func IsBlockedPlexIP(ip net.IP) bool {
	return !ip.IsGlobalUnicast() || ip.IsLoopback() ||
		ip.Equal(net.ParseIP("100.100.100.200")) || ip.Equal(net.ParseIP("fd00:ec2::254"))
}

// ValidateIntegrationURL validates an HTTP(S) integration URL (Sonarr/Radarr/rclone/download client),
// blocking credentials and cloud link-local/metadata endpoints while allowing local container/loopback hosts.
func ValidateIntegrationURL(raw string) (string, error) {
	clean, err := ValidateHTTPURL(raw, false)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(clean)
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() ||
			ip.Equal(net.ParseIP("100.100.100.200")) || ip.Equal(net.ParseIP("fd00:ec2::254")) {
			return "", fmt.Errorf("metadata and link-local addresses are blocked")
		}
	} else if strings.EqualFold(host, "metadata.google.internal") || strings.EqualFold(host, "metadata") {
		return "", fmt.Errorf("metadata hosts are blocked")
	}
	return clean, nil
}

// ValidatePlexURL validates a media server URL and blocks SSRF metadata/loopback targets.
func ValidatePlexURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("URL scheme must be http or https")
	}
	if u.User != nil {
		return "", fmt.Errorf("credentials in URL are not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("URL host is required")
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedPlexIP(ip) {
			return "", fmt.Errorf("loopback and link-local metadata addresses are blocked")
		}
	} else if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".internal") {
		return "", fmt.Errorf("localhost and internal metadata hosts are blocked")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// RedactSecret replaces any occurrence of secret in text with "[REDACTED]".
func RedactSecret(text string, secrets ...string) string {
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) >= 4 && strings.Contains(text, s) {
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	return text
}

type PathMapping struct {
	Remote string `json:"remote"`
	Local  string `json:"local"`
}

// DisplayPreferences stores global UI formatting preferences in SQLite app_settings.
type DisplayPreferences struct {
	NumberLocale    string `json:"number_locale"`
	DateTimeLocale  string `json:"datetime_locale"`
	TimeFormat      string `json:"time_format"`
	DefaultPageSize int    `json:"default_page_size"`
}

// DefaultDisplayPreferences returns default UI formatting preferences.
func DefaultDisplayPreferences() DisplayPreferences {
	return DisplayPreferences{
		NumberLocale:    "de-DE",
		DateTimeLocale:  "de-DE",
		TimeFormat:      "24h",
		DefaultPageSize: 50,
	}
}

// SanitizeDisplayPreferences normalizes DisplayPreferences to allowlisted values.
func SanitizeDisplayPreferences(p DisplayPreferences) DisplayPreferences {
	switch p.NumberLocale {
	case "de-DE", "en-US", "de-CH", "en-GB", "fr-FR", "es-ES", "it-IT", "en-IN", "ar-EG", "sv-SE", "ja-JP", "zh-CN", "ko-KR", "pt-BR", "nl-NL", "pl-PL":
	default:
		p.NumberLocale = "de-DE"
	}
	switch p.DateTimeLocale {
	case "sv-SE", "de-DE", "en-US", "en-GB", "en-CA", "de-CH", "fr-FR", "es-ES", "it-IT", "nl-NL", "ja-JP", "zh-CN", "ko-KR", "pt-BR", "ar-SA":
	default:
		p.DateTimeLocale = "de-DE"
	}
	switch p.TimeFormat {
	case "12h", "24h":
	default:
		p.TimeFormat = "24h"
	}
	if p.DefaultPageSize != 50 && p.DefaultPageSize != 100 && p.DefaultPageSize != 250 {
		p.DefaultPageSize = 50
	}
	return p
}

// ScannerConfig stores per-server continuous scanner settings.
type ScannerConfig struct {
	LibraryDiscoveryPending    bool                   `json:"library_discovery_pending"`
	Uploads                    *UploadConfig          `json:"uploads,omitempty"`
	Arr                        *ArrConfig             `json:"arr,omitempty"`
	PreviewProvider            *PreviewProviderConfig `json:"preview_provider,omitempty"`
	EnabledLibraries           []string               `json:"enabled_libraries"`
	LibraryPriority            []string               `json:"library_priority"`
	LibraryTriggers            map[string][]string    `json:"library_triggers"`
	BestEffort                 map[string][]string    `json:"best_effort,omitempty"`
	LibraryCapabilities        map[string][]string    `json:"library_capabilities"`
	Triggers                   []string               `json:"triggers"`
	OrderStrategy              string                 `json:"order_strategy"`
	DriveBudgetGiB             float64                `json:"drive_budget_gib"`
	DriveWindowHours           float64                `json:"drive_window_hours"`
	MaxAttempts                int                    `json:"max_attempts"`
	InterItemDelaySeconds      int                    `json:"inter_item_delay_seconds"`
	MaxItemScanMinutes         int                    `json:"max_item_scan_minutes"`
	CircuitBreakerThreshold    int                    `json:"circuit_breaker_threshold"`
	CatalogRefreshMinutes      int                    `json:"catalog_refresh_minutes"`
	FullSyncIntervalHours      int                    `json:"full_sync_interval_hours"`
	IndexWorkers               int                    `json:"index_workers"`
	BulkPageSize               int                    `json:"bulk_page_size"`
	MaxActiveStreams           int                    `json:"max_active_streams"`
	RetryInitialSeconds        int                    `json:"retry_initial_seconds"`
	RetryMaxSeconds            int                    `json:"retry_max_seconds"`
	PauseOnActiveStreams       bool                   `json:"pause_on_active_streams"`
	PauseOnTranscodesOnly      bool                   `json:"pause_on_transcodes_only"`
	RespectPlexLibrarySettings bool                   `json:"respect_plex_library_settings"`
	DryRun                     bool                   `json:"dry_run"`
	QuietHoursEnabled          bool                   `json:"quiet_hours_enabled"`
	QuietHoursStart            int                    `json:"quiet_hours_start"`
	QuietHoursEnd              int                    `json:"quiet_hours_end"`
	WebhookPrioritizeTop       bool                   `json:"webhook_prioritize_top"`
	WebhookHoldSeconds         int                    `json:"webhook_hold_seconds"`
	ArrAutoscanEnabled         bool                   `json:"arr_autoscan_enabled"`
	WebhookDebounceSeconds     int                    `json:"webhook_debounce_seconds"`
	WebhookMaxWaitSeconds      int                    `json:"webhook_max_wait_seconds"`
	WebhookPickupWaitSeconds   int                    `json:"webhook_pickup_wait_seconds"`
	HoldPlayingItems           bool                   `json:"hold_playing_items"`
	PathMappings               []PathMapping          `json:"path_mappings"`
	LogRetentionDays           int                    `json:"log_retention_days"`
	HistoryRetentionDays       int                    `json:"history_retention_days"`
	MaxLogRows                 int                    `json:"max_log_rows"`
	Paused                     bool                   `json:"paused"`
	PausedUntil                float64                `json:"paused_until"`
}

func DefaultScannerConfig() ScannerConfig {
	return ScannerConfig{
		EnabledLibraries:           []string{},
		LibraryPriority:            []string{},
		LibraryTriggers:            map[string][]string{},
		LibraryCapabilities:        map[string][]string{},
		Triggers:                   []string{"analyze", "loudness", "chapters", "intros"},
		OrderStrategy:              "season_first",
		DriveBudgetGiB:             450,
		DriveWindowHours:           24,
		MaxAttempts:                3,
		InterItemDelaySeconds:      5,
		MaxItemScanMinutes:         45,
		CircuitBreakerThreshold:    5,
		CatalogRefreshMinutes:      60,
		FullSyncIntervalHours:      24,
		IndexWorkers:               4,
		BulkPageSize:               200,
		MaxActiveStreams:           1,
		RetryInitialSeconds:        300,
		RetryMaxSeconds:            86400,
		PauseOnActiveStreams:       true,
		PauseOnTranscodesOnly:      false,
		RespectPlexLibrarySettings: true,
		DryRun:                     false,
		QuietHoursEnabled:          false,
		QuietHoursStart:            19,
		QuietHoursEnd:              23,
		WebhookPrioritizeTop:       true,
		WebhookHoldSeconds:         60,
		ArrAutoscanEnabled:         true,
		WebhookDebounceSeconds:     30,
		WebhookMaxWaitSeconds:      180,
		WebhookPickupWaitSeconds:   15,
		HoldPlayingItems:           true,
		PathMappings:               []PathMapping{},
		LogRetentionDays:           14,
		HistoryRetentionDays:       30,
		MaxLogRows:                 5000,
		Paused:                     false,
		PausedUntil:                0,
	}
}

func SanitizeScannerConfig(c ScannerConfig) ScannerConfig {
	c.RespectPlexLibrarySettings = true
	c.EnabledLibraries = SanitizeStringSlice(c.EnabledLibraries, 256, 256)
	c.LibraryPriority = SanitizeStringSlice(c.LibraryPriority, 256, 256)
	validCaps := make(map[string]bool, len(AllCapabilities))
	for _, capName := range AllCapabilities {
		validCaps[capName] = true
	}
	validTrigs := map[string]bool{"analyze": true, "loudness": true, "chapters": true, "intros": true, "ads": true}

	cleanLibTrigs := make(map[string][]string, len(c.LibraryTriggers))
	for k, vals := range c.LibraryTriggers {
		ck := SanitizeText(k, 256)
		if ck == "" {
			continue
		}
		var kept []string
		for _, v := range vals {
			if validTrigs[v] {
				kept = append(kept, v)
			}
		}
		cleanLibTrigs[ck] = kept
	}
	c.LibraryTriggers = cleanLibTrigs

	cleanLibCaps := make(map[string][]string, len(c.LibraryCapabilities))
	for k, vals := range c.LibraryCapabilities {
		ck := SanitizeText(k, 256)
		if ck == "" {
			continue
		}
		kept := make([]string, 0, len(vals))
		seen := make(map[string]bool, len(vals))
		for _, v := range vals {
			if validCaps[v] && !seen[v] {
				seen[v] = true
				kept = append(kept, v)
			}
		}
		cleanLibCaps[ck] = kept
	}
	c.LibraryCapabilities = cleanLibCaps
	best := map[string][]string{}
	for lib, caps := range cleanLibCaps {
		for _, cap := range caps {
			for _, optional := range c.BestEffort[lib] {
				if optional == cap {
					best[lib] = append(best[lib], cap)
					break
				}
			}
		}
	}
	c.BestEffort = best

	var cleanTrigs []string
	for _, t := range c.Triggers {
		if validTrigs[t] {
			cleanTrigs = append(cleanTrigs, t)
		}
	}
	if len(cleanTrigs) == 0 {
		cleanTrigs = []string{"analyze", "loudness"}
	}
	c.Triggers = cleanTrigs
	switch c.OrderStrategy {
	case "season_first", "newest_first", "oldest_first", "smallest_first", "largest_first", "alphabetical", "alphabetical_desc", "fewest_attempts_first":
	default:
		c.OrderStrategy = "season_first"
	}
	c.DriveBudgetGiB = clampFloat(c.DriveBudgetGiB, 1, 100000, 450)
	c.DriveWindowHours = clampFloat(c.DriveWindowHours, 0.5, 720, 24)
	c.MaxAttempts = clampInt(c.MaxAttempts, 1, 20, 3)
	c.InterItemDelaySeconds = clampInt(c.InterItemDelaySeconds, 0, 3600, 5)
	c.MaxItemScanMinutes = clampInt(c.MaxItemScanMinutes, 1, 360, 45)
	c.CircuitBreakerThreshold = clampInt(c.CircuitBreakerThreshold, 2, 50, 5)
	c.CatalogRefreshMinutes = clampInt(c.CatalogRefreshMinutes, 0, 1440, 60)
	c.FullSyncIntervalHours = clampInt(c.FullSyncIntervalHours, 0, 720, 24)
	c.IndexWorkers = clampInt(c.IndexWorkers, 1, 16, 4)
	c.BulkPageSize = clampInt(c.BulkPageSize, 50, 500, 200)
	c.MaxActiveStreams = clampInt(c.MaxActiveStreams, 1, 50, 1)
	c.RetryInitialSeconds = clampInt(c.RetryInitialSeconds, 10, 86400, 300)
	c.RetryMaxSeconds = clampInt(c.RetryMaxSeconds, 30, 604800, 86400)
	c.QuietHoursStart = clampInt(c.QuietHoursStart, 0, 23, 19)
	c.QuietHoursEnd = clampInt(c.QuietHoursEnd, 0, 23, 23)
	c.WebhookHoldSeconds = clampInt(c.WebhookHoldSeconds, 0, 3600, 60)
	c.WebhookDebounceSeconds = clampInt(c.WebhookDebounceSeconds, 0, 600, 30)
	c.WebhookMaxWaitSeconds = clampInt(c.WebhookMaxWaitSeconds, 10, 1800, 180)
	c.WebhookPickupWaitSeconds = clampInt(c.WebhookPickupWaitSeconds, 2, 120, 15)
	c.LogRetentionDays = clampInt(c.LogRetentionDays, 1, 365, 14)
	c.HistoryRetentionDays = clampInt(c.HistoryRetentionDays, 1, 365, 30)
	c.MaxLogRows = clampInt(c.MaxLogRows, 500, 100000, 5000)
	cleanMaps := make([]PathMapping, 0, len(c.PathMappings))
	for _, pm := range c.PathMappings {
		rem := strings.TrimRight(SanitizeText(pm.Remote, 512), "/")
		loc := strings.TrimRight(SanitizeText(pm.Local, 512), "/")
		if rem != "" && loc != "" {
			cleanMaps = append(cleanMaps, PathMapping{Remote: rem, Local: loc})
		}
	}
	c.PathMappings = cleanMaps
	if !isFinite(c.PausedUntil) || c.PausedUntil < 0 {
		c.PausedUntil = 0
	}
	return c
}

func clampInt(v, minV, maxV, def int) int {
	if v < minV || v > maxV {
		if v == 0 && minV > 0 {
			return def
		}
		if v < minV {
			return minV
		}
		return maxV
	}
	return v
}

func clampFloat(v, minV, maxV, def float64) float64 {
	if !isFinite(v) || v == 0 {
		return def
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func ParseTrustedProxies(values []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if ip, err := netip.ParseAddr(value); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(ip, ip.BitLen()))
		} else if prefix, err := netip.ParsePrefix(value); err == nil && prefix.Bits() > 0 && !prefix.Addr().Is4In6() {
			prefixes = append(prefixes, prefix.Masked())
		} else {
			return nil, fmt.Errorf("invalid proxy IP or CIDR %q", value)
		}
	}
	return prefixes, nil
}
