package config

import (
	"testing"
)

func TestArrConfigValidate(t *testing.T) {
	cfg := DefaultArrConfig()
	cfg.Enabled = true
	cfg.SyncIntervalMinutes = 0
	cfg.Hunter.MissingBurstCount = 999
	cfg.Hunter.SonarrSearchMode = "INVALID"
	cfg.Hunter.RecentGrabWindowHours = 999
	cfg.Hunter.PostReleaseGraceHours = -5
	cfg.Cleaner.StalledMaxStrikes = 0
	cfg.Cleaner.ImportPatternMode = "INCLUDE"
	cfg.Instances = []ArrInstance{
		{
			Name:      "Radarr",
			Kind:      "radarr",
			URL:       "http://radarr:7878/",
			APIKey:    "abc1234567890",
			SSLVerify: true,
			Enabled:   true,
			Library:   "Movies",
			PathMappings: []PathMapping{
				{Remote: "/data/movies/", Local: "/media/movies/"},
			},
		},
		{
			Name:      "Sonarr",
			Kind:      "SONARR",
			URL:       "https://sonarr.local:8989",
			APIKey:    "xyz0987654321",
			SSLVerify: false,
			Enabled:   true,
			Library:   "TV Shows",
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid config, got: %v", err)
	}
	if cfg.SyncIntervalMinutes != 15 {
		t.Fatalf("expected default sync interval 15, got %d", cfg.SyncIntervalMinutes)
	}
	if cfg.Hunter.MissingBurstCount != 50 {
		t.Fatalf("expected clamped burst count 50, got %d", cfg.Hunter.MissingBurstCount)
	}
	if cfg.Cleaner.StalledMaxStrikes != 3 {
		t.Fatalf("expected default stalled max strikes 3, got %d", cfg.Cleaner.StalledMaxStrikes)
	}
	if cfg.Hunter.SonarrSearchMode != "smart" || cfg.Hunter.RecentGrabWindowHours != 168 || cfg.Hunter.PostReleaseGraceHours != 0 {
		t.Fatalf("unexpected hunter bounds: mode=%q grab=%d grace=%d", cfg.Hunter.SonarrSearchMode, cfg.Hunter.RecentGrabWindowHours, cfg.Hunter.PostReleaseGraceHours)
	}
	if cfg.Cleaner.ImportPatternMode != "include" {
		t.Fatalf("expected normalized import_pattern_mode=include, got %q", cfg.Cleaner.ImportPatternMode)
	}
	if cfg.Instances[0].URL != "http://radarr:7878" {
		t.Fatalf("expected trailing slash trimmed, got %q", cfg.Instances[0].URL)
	}
	if cfg.Instances[0].PathMappings[0].Remote != "/data/movies" {
		t.Fatalf("expected mapping trailing slash trimmed, got %+v", cfg.Instances[0].PathMappings[0])
	}
	if cfg.Instances[1].Kind != "sonarr" {
		t.Fatalf("expected normalized kind sonarr, got %q", cfg.Instances[1].Kind)
	}

	// Metadata / invalid URL enforcement
	badURL := cfg
	badURL.Instances = []ArrInstance{{Name: "Radarr", Kind: "radarr", URL: "http://169.254.169.254/latest", APIKey: "secret", Enabled: true}}
	if err := badURL.Validate(); err == nil {
		t.Fatal("expected metadata IP URL to be rejected")
	}

	// Duplicate names should fail
	dup := cfg
	dup.Instances = []ArrInstance{cfg.Instances[0], cfg.Instances[0]}
	if err := dup.Validate(); err == nil {
		t.Fatal("expected duplicate instance name error")
	}

	// Unsupported kind should fail
	badKind := cfg
	badKind.Instances = []ArrInstance{{Name: "Lidarr", Kind: "lidarr", URL: "http://lidarr:8686", APIKey: "secret", Enabled: true}}
	if err := badKind.Validate(); err == nil {
		t.Fatal("expected unsupported kind error")
	}

	// Enabled instance without API key should fail when Arr enabled
	noKey := cfg
	noKey.Instances = []ArrInstance{{Name: "Radarr", Kind: "radarr", URL: "http://radarr:7878", Enabled: true}}
	if err := noKey.Validate(); err == nil {
		t.Fatal("expected missing api_key error")
	}
}

func TestArrInstanceResolveAPIKey(t *testing.T) {
	inst := ArrInstance{
		Name:    "Radarr 4K",
		Kind:    "radarr",
		URL:     "http://radarr:7878",
		APIKey:  "direct-radarr-secret-123",
		Enabled: true,
	}
	resolved, err := inst.ResolveAPIKey()
	if err != nil || resolved != "direct-radarr-secret-123" {
		t.Fatalf("ResolveAPIKey failed: %q %v", resolved, err)
	}
	instEmpty := ArrInstance{Name: "Empty", Kind: "radarr", URL: "http://radarr:7878", Enabled: true}
	if _, err := instEmpty.ResolveAPIKey(); err == nil {
		t.Fatal("expected missing API key to fail")
	}
}
