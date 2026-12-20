package config

import (
	"fmt"
	"strings"
)

// ArrConfig holds per-server Sonarr/Radarr integration, periodic smart
// search bursts, and strike-based download queue cleaning settings.
type ArrConfig struct {
	Enabled             bool             `yaml:"enabled" json:"enabled"`
	SyncIntervalMinutes int              `yaml:"sync_interval_minutes" json:"sync_interval_minutes"`
	Instances           []ArrInstance    `yaml:"instances" json:"instances"`
	Hunter              ArrHunterConfig  `yaml:"hunter" json:"hunter"`
	Cleaner             ArrCleanerConfig `yaml:"cleaner" json:"cleaner"`
}

// ArrInstance defines a single Sonarr or Radarr instance linked to a Plex server.
type ArrInstance struct {
	Name         string        `json:"name"`
	Kind         string        `json:"kind"` // "sonarr" | "radarr"
	URL          string        `json:"url"`
	APIKey       string        `json:"api_key,omitempty"`
	HasAPIKey    bool          `json:"has_api_key,omitempty"`
	SSLVerify    bool          `json:"ssl_verify"`
	Enabled      bool          `json:"enabled"`
	Library      string        `json:"library"`
	PathMappings []PathMapping `json:"path_mappings"`
}

// ArrHunterConfig configures periodic burst searches for missing and cutoff-unmet media.
type ArrHunterConfig struct {
	Enabled                bool   `yaml:"enabled" json:"enabled"`
	MissingEnabled         bool   `yaml:"missing_enabled" json:"missing_enabled"`
	MissingIntervalMinutes int    `yaml:"missing_interval_minutes" json:"missing_interval_minutes"`
	MissingBurstCount      int    `yaml:"missing_burst_count" json:"missing_burst_count"`
	CutoffEnabled          bool   `yaml:"cutoff_enabled" json:"cutoff_enabled"`
	CutoffIntervalMinutes  int    `yaml:"cutoff_interval_minutes" json:"cutoff_interval_minutes"`
	CutoffBurstCount       int    `yaml:"cutoff_burst_count" json:"cutoff_burst_count"`
	CooldownHours          int    `yaml:"cooldown_hours" json:"cooldown_hours"`
	RecentGrabWindowHours  int    `yaml:"recent_grab_window_hours" json:"recent_grab_window_hours"`
	PostReleaseGraceHours  int    `yaml:"post_release_grace_hours" json:"post_release_grace_hours"`
	SonarrSearchMode       string `yaml:"sonarr_search_mode" json:"sonarr_search_mode"` // "smart" | "season" | "episode"
	MonitoredOnly          bool   `yaml:"monitored_only" json:"monitored_only"`
	SkipUnreleased         bool   `yaml:"skip_unreleased" json:"skip_unreleased"`
	MaxQueueItems          int    `yaml:"max_queue_items" json:"max_queue_items"`
	SearchDelaySeconds     int    `yaml:"search_delay_seconds" json:"search_delay_seconds"`
	RespectQuietHours      bool   `yaml:"respect_quiet_hours" json:"respect_quiet_hours"`
}

// ArrCleanerConfig configures strike-based stuck/failed queue cleanup via Sonarr/Radarr.
type ArrCleanerConfig struct {
	MaxRemovals                  int      `json:"max_removals" yaml:"max_removals"`
	Enabled                      bool     `yaml:"enabled" json:"enabled"`
	IntervalMinutes              int      `yaml:"interval_minutes" json:"interval_minutes"`
	StalledEnabled               bool     `yaml:"stalled_enabled" json:"stalled_enabled"`
	StalledMaxStrikes            int      `yaml:"stalled_max_strikes" json:"stalled_max_strikes"`
	StalledMinProgressDeltaBytes int64    `yaml:"stalled_min_progress_delta_bytes" json:"stalled_min_progress_delta_bytes"`
	SlowEnabled                  bool     `yaml:"slow_enabled" json:"slow_enabled"`
	SlowMaxStrikes               int      `yaml:"slow_max_strikes" json:"slow_max_strikes"`
	SlowMinSpeedKiBps            int64    `yaml:"slow_min_speed_kibps" json:"slow_min_speed_kibps"`
	SlowMaxETAMinutes            int      `yaml:"slow_max_eta_minutes" json:"slow_max_eta_minutes"`
	ImportFailedEnabled          bool     `yaml:"import_failed_enabled" json:"import_failed_enabled"`
	ImportFailedMaxStrikes       int      `yaml:"import_failed_max_strikes" json:"import_failed_max_strikes"`
	ImportPatternMode            string   `yaml:"import_pattern_mode" json:"import_pattern_mode"` // "exclude" | "include"
	IgnorePatterns               []string `yaml:"ignore_patterns" json:"ignore_patterns"`
	ProcessNoContentID           bool     `yaml:"process_no_content_id" json:"process_no_content_id"`
	AutoForceImport              bool     `yaml:"auto_force_import" json:"auto_force_import"`
	ResetStrikesOnProgress       bool     `yaml:"reset_strikes_on_progress" json:"reset_strikes_on_progress"`
	RemoveFromClient             bool     `yaml:"remove_from_client" json:"remove_from_client"`
	ChangeCategory               bool     `yaml:"change_category" json:"change_category"`
	BlocklistRelease             bool     `yaml:"blocklist_release" json:"blocklist_release"`
	TriggerRedownload            bool     `yaml:"trigger_redownload" json:"trigger_redownload"`
	DryRun                       bool     `yaml:"dry_run" json:"dry_run"`
}

// DefaultArrConfig returns safe, sensible defaults for *arr orchestration.
func DefaultArrConfig() ArrConfig {
	return ArrConfig{
		Enabled:             false,
		SyncIntervalMinutes: 15,
		Instances:           []ArrInstance{},
		Hunter: ArrHunterConfig{
			Enabled:                false,
			MissingEnabled:         true,
			MissingIntervalMinutes: 60,
			MissingBurstCount:      5,
			CutoffEnabled:          true,
			CutoffIntervalMinutes:  120,
			CutoffBurstCount:       5,
			CooldownHours:          72,
			RecentGrabWindowHours:  24,
			PostReleaseGraceHours:  6,
			SonarrSearchMode:       "smart",
			MonitoredOnly:          true,
			SkipUnreleased:         true,
			MaxQueueItems:          50,
			SearchDelaySeconds:     5,
			RespectQuietHours:      false,
		},
		Cleaner: ArrCleanerConfig{
			Enabled:                      false,
			IntervalMinutes:              5,
			StalledEnabled:               true,
			StalledMaxStrikes:            3,
			StalledMinProgressDeltaBytes: 0,
			SlowEnabled:                  true,
			SlowMaxStrikes:               3,
			SlowMinSpeedKiBps:            100,
			SlowMaxETAMinutes:            1440,
			ImportFailedEnabled:          true,
			MaxRemovals:                  20, ImportFailedMaxStrikes: 3,
			ImportPatternMode:      "exclude",
			IgnorePatterns:         []string{},
			ProcessNoContentID:     false,
			AutoForceImport:        false,
			ResetStrikesOnProgress: true,
			RemoveFromClient:       true,
			ChangeCategory:         false,
			BlocklistRelease:       true,
			TriggerRedownload:      true,
			DryRun:                 false,
		},
	}
}

// Validate normalizes and validates an ArrConfig.
func (c *ArrConfig) Validate() error {
	if c == nil {
		return nil
	}
	c.SyncIntervalMinutes = clampInt(c.SyncIntervalMinutes, 1, 1440, 15)

	// Hunter bounds
	c.Hunter.MissingIntervalMinutes = clampInt(c.Hunter.MissingIntervalMinutes, 5, 10080, 60)
	c.Hunter.MissingBurstCount = clampInt(c.Hunter.MissingBurstCount, 1, 50, 5)
	c.Hunter.CutoffIntervalMinutes = clampInt(c.Hunter.CutoffIntervalMinutes, 5, 10080, 120)
	c.Hunter.CutoffBurstCount = clampInt(c.Hunter.CutoffBurstCount, 1, 50, 5)
	c.Hunter.CooldownHours = clampInt(c.Hunter.CooldownHours, 1, 720, 72)
	if c.Hunter.RecentGrabWindowHours < 0 {
		c.Hunter.RecentGrabWindowHours = 0
	} else if c.Hunter.RecentGrabWindowHours > 168 {
		c.Hunter.RecentGrabWindowHours = 168
	}
	if c.Hunter.PostReleaseGraceHours < 0 {
		c.Hunter.PostReleaseGraceHours = 0
	} else if c.Hunter.PostReleaseGraceHours > 168 {
		c.Hunter.PostReleaseGraceHours = 168
	}
	switch strings.ToLower(strings.TrimSpace(c.Hunter.SonarrSearchMode)) {
	case "episode", "season", "smart":
		c.Hunter.SonarrSearchMode = strings.ToLower(strings.TrimSpace(c.Hunter.SonarrSearchMode))
	default:
		c.Hunter.SonarrSearchMode = "smart"
	}
	if c.Hunter.MaxQueueItems < 0 {
		c.Hunter.MaxQueueItems = 0
	} else if c.Hunter.MaxQueueItems > 5000 {
		c.Hunter.MaxQueueItems = 5000
	}
	if c.Hunter.SearchDelaySeconds < 0 {
		c.Hunter.SearchDelaySeconds = 0
	} else if c.Hunter.SearchDelaySeconds > 120 {
		c.Hunter.SearchDelaySeconds = 120
	}

	// Cleaner bounds
	c.Cleaner.MaxRemovals = clampInt(c.Cleaner.MaxRemovals, 1, 100, 20)
	c.Cleaner.IntervalMinutes = clampInt(c.Cleaner.IntervalMinutes, 1, 1440, 5)
	c.Cleaner.StalledMaxStrikes = clampInt(c.Cleaner.StalledMaxStrikes, 1, 50, 3)
	if c.Cleaner.StalledMinProgressDeltaBytes < 0 {
		c.Cleaner.StalledMinProgressDeltaBytes = 0
	} else if c.Cleaner.StalledMinProgressDeltaBytes > 1<<30 {
		c.Cleaner.StalledMinProgressDeltaBytes = 1 << 30
	}
	c.Cleaner.SlowMaxStrikes = clampInt(c.Cleaner.SlowMaxStrikes, 1, 50, 3)
	if c.Cleaner.SlowMinSpeedKiBps < 0 {
		c.Cleaner.SlowMinSpeedKiBps = 0
	} else if c.Cleaner.SlowMinSpeedKiBps > 1048576 {
		c.Cleaner.SlowMinSpeedKiBps = 1048576
	}
	if c.Cleaner.SlowMaxETAMinutes < 0 {
		c.Cleaner.SlowMaxETAMinutes = 0
	} else if c.Cleaner.SlowMaxETAMinutes > 43200 {
		c.Cleaner.SlowMaxETAMinutes = 43200
	}
	c.Cleaner.ImportFailedMaxStrikes = clampInt(c.Cleaner.ImportFailedMaxStrikes, 1, 50, 3)
	switch strings.ToLower(strings.TrimSpace(c.Cleaner.ImportPatternMode)) {
	case "include", "exclude":
		c.Cleaner.ImportPatternMode = strings.ToLower(strings.TrimSpace(c.Cleaner.ImportPatternMode))
	default:
		c.Cleaner.ImportPatternMode = "exclude"
	}
	c.Cleaner.IgnorePatterns = SanitizeStringSlice(c.Cleaner.IgnorePatterns, 64, 256)

	if len(c.Instances) > 16 {
		return fmt.Errorf("arr.instances supports up to 16 instances")
	}
	if c.Instances == nil {
		c.Instances = []ArrInstance{}
	}
	seenNames := map[string]bool{}
	seenURLs := map[string]bool{}
	for i := range c.Instances {
		inst := &c.Instances[i]
		inst.Name = SanitizeText(inst.Name, 64)
		if inst.Name == "" {
			return fmt.Errorf("arr.instances[%d]: name is required", i)
		}
		nameKey := strings.ToLower(inst.Name)
		if seenNames[nameKey] {
			return fmt.Errorf("arr.instances: duplicate instance name %q", inst.Name)
		}
		seenNames[nameKey] = true

		inst.Kind = strings.ToLower(strings.TrimSpace(inst.Kind))
		if inst.Kind != "sonarr" && inst.Kind != "radarr" {
			return fmt.Errorf("arr.instances[%d]: kind must be sonarr or radarr", i)
		}

		var err error
		inst.URL, err = ValidateIntegrationURL(inst.URL)
		if err != nil {
			return fmt.Errorf("arr.instances[%d].url: %w", i, err)
		}
		urlKey := strings.ToLower(inst.URL)
		if seenURLs[urlKey] {
			return fmt.Errorf("arr.instances[%d]: duplicate URL %q", i, inst.URL)
		}
		seenURLs[urlKey] = true

		inst.Library = SanitizeText(inst.Library, 256)
		cleanMaps := make([]PathMapping, 0, len(inst.PathMappings))
		for _, pm := range inst.PathMappings {
			rem := strings.TrimRight(SanitizeText(pm.Remote, 512), "/")
			loc := strings.TrimRight(SanitizeText(pm.Local, 512), "/")
			if rem != "" && loc != "" {
				cleanMaps = append(cleanMaps, PathMapping{Remote: rem, Local: loc})
			}
		}
		inst.PathMappings = cleanMaps

		if inst.APIKey != "" {
			inst.APIKey, err = ValidateSecretValue(inst.APIKey, fmt.Sprintf("arr.instances[%d].api_key", i))
			if err != nil {
				return err
			}
		}
		if c.Enabled && inst.Enabled && inst.APIKey == "" {
			return fmt.Errorf("arr.instances[%d]: api_key is required for enabled instance %q", i, inst.Name)
		}
	}
	return nil
}

// ResolveAPIKey returns the validated API key for the instance.
func (inst ArrInstance) ResolveAPIKey() (string, error) {
	if strings.TrimSpace(inst.APIKey) != "" {
		return ValidateSecretValue(inst.APIKey, "api_key")
	}
	return "", fmt.Errorf("API key is not configured for %s", inst.Name)
}
