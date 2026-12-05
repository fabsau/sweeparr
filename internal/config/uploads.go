package config

import (
	"fmt"
	"math"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// UploadConfig can be managed by YAML or by an administrator. The rclone service must share the source
// paths and the private staging directory with Sweeparr.
type UploadConfig struct {
	Password                    string              `yaml:"-" json:"-"`
	AccountErrorCooldownMinutes int                 `yaml:"account_error_cooldown_minutes" json:"account_error_cooldown_minutes"`
	RequestCooldownSeconds      int                 `yaml:"request_cooldown_seconds" json:"request_cooldown_seconds"`
	IgnoreLocalStreams          bool                `yaml:"ignore_local_streams" json:"ignore_local_streams"`
	StallTimeoutSeconds         int                 `yaml:"stall_timeout_seconds" json:"stall_timeout_seconds"`
	QuotaCooldownMinutes        int                 `yaml:"quota_cooldown_minutes" json:"quota_cooldown_minutes"`
	Enabled                     bool                `yaml:"enabled" json:"enabled"`
	RcloneURL                   string              `yaml:"rclone_url" json:"rclone_url"`
	RcloneUser                  string              `yaml:"rclone_user" json:"rclone_user"`
	RcloneSecretFile            string              `yaml:"rclone_password_file" json:"rclone_password_file"`
	StagingDir                  string              `yaml:"staging_dir" json:"staging_dir"`
	Mappings                    []UploadMapping     `yaml:"mappings" json:"mappings"`
	StreamLimits                []UploadRate        `yaml:"stream_limits" json:"stream_limits"`
	MinAgeSeconds               int                 `yaml:"minimum_age_seconds" json:"minimum_age_seconds"`
	MaxAttempts                 int                 `yaml:"max_attempts" json:"max_attempts"`
	DownloadClients             []DownloadClient    `yaml:"download_clients" json:"download_clients"`
	Hours                       *UploadHours        `yaml:"active_hours" json:"active_hours"`
	Maintenance                 []UploadMaintenance `yaml:"maintenance" json:"maintenance"`
}

type UploadMapping struct {
	AnalysisMode         string            `yaml:"analysis_mode" json:"analysis_mode"`
	AfterUploadTask      string            `yaml:"after_upload_task" json:"after_upload_task"`
	StartSizeGiB         float64           `yaml:"start_size_gib" json:"start_size_gib"`
	CheckIntervalMinutes int               `yaml:"check_interval_minutes" json:"check_interval_minutes"`
	RemoveEmptyDirDepth  int               `yaml:"remove_empty_dir_depth" json:"remove_empty_dir_depth"`
	Unthrottled          bool              `yaml:"unthrottled" json:"unthrottled"`
	RcloneOptions        RcloneOptions     `yaml:"rclone_options" json:"rclone_options"`
	ErrorRules           []UploadErrorRule `yaml:"error_rules" json:"error_rules"`
	Source               string            `yaml:"source" json:"source"`
	Destination          string            `yaml:"destination" json:"destination"`
	Remote               string            `yaml:"remote" json:"remote"`
	Accounts             []string          `yaml:"service_accounts" json:"service_accounts"`
	Exclude              []string          `yaml:"exclude" json:"exclude"`
	VerifiedRemoteMount  string            `yaml:"verified_remote_mount" json:"verified_remote_mount"`
}

type UploadRate struct {
	Streams            int   `yaml:"streams" json:"streams"`
	UploadKiBps        int64 `yaml:"upload_kibps" json:"upload_kibps"`
	DownloadKiBps      int64 `yaml:"download_kibps" json:"download_kibps"`
	TorrentUploadKiBps int64 `yaml:"torrent_upload_kibps" json:"torrent_upload_kibps"`
}

type DownloadClient struct {
	Name       string `yaml:"name" json:"name"`
	Kind       string `yaml:"kind" json:"kind"`
	URL        string `yaml:"url" json:"url"`
	SecretFile string `yaml:"secret_file" json:"secret_file"`
	Username   string `yaml:"username" json:"username"`
}

var uploadRemoteName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func lockedUploadDirectory(raw string) (string, error) {
	clean, err := ValidateSafePath(raw)
	if err != nil || !filepath.IsAbs(clean) || clean == "/" {
		return "", fmt.Errorf("a non-root absolute path is required")
	}
	return clean, nil
}

func (c *UploadConfig) Validate() error {
	if c == nil || !c.Enabled {
		return nil
	}
	var err error
	c.RcloneURL, err = ValidateHTTPURL(c.RcloneURL, false)
	if err != nil {
		return fmt.Errorf("uploads.rclone_url: %w", err)
	}
	if strings.TrimSpace(c.RcloneUser) == "" || HasControlChars(c.RcloneUser) || strings.Contains(c.RcloneUser, ":") {
		return fmt.Errorf("uploads.rclone_user is required")
	}
	if c.Password == "" {
		c.RcloneSecretFile, err = lockedUploadDirectory(c.RcloneSecretFile)
		if err != nil {
			return fmt.Errorf("uploads.rclone_password_file: %w", err)
		}
	} else if len(c.Password) > 512 || HasControlChars(c.Password) {
		return fmt.Errorf("invalid rclone password")
	}
	c.StagingDir, err = lockedUploadDirectory(c.StagingDir)
	if err != nil {
		return fmt.Errorf("uploads.staging_dir: %w", err)
	}
	if len(c.Mappings) < 1 || len(c.Mappings) > 32 {
		return fmt.Errorf("uploads requires between 1 and 32 source mappings")
	}
	seen := map[string]bool{}
	for i := range c.Mappings {
		m := &c.Mappings[i]
		if m.AnalysisMode == "" {
			m.AnalysisMode = "required"
		}
		if m.AnalysisMode != "required" && m.AnalysisMode != "none" {
			return fmt.Errorf("uploads.mappings[%d].analysis_mode must be required or none", i)
		}
		if math.IsNaN(m.StartSizeGiB) || math.IsInf(m.StartSizeGiB, 0) || m.StartSizeGiB < 0 || m.StartSizeGiB > 100000 || m.CheckIntervalMinutes < 0 || m.CheckIntervalMinutes > 1440 || m.RemoveEmptyDirDepth < 0 || m.RemoveEmptyDirDepth > 64 {
			return fmt.Errorf("uploads.mappings[%d]: source scheduling is out of range", i)
		}
		if err := ValidateRcloneOptions(m.RcloneOptions); err != nil {
			return err
		}
		if err := ValidateUploadRules(m.ErrorRules); err != nil {
			return err
		}
		m.Source, err = lockedUploadDirectory(m.Source)
		if err != nil || seen[m.Source] || m.Source == c.StagingDir || strings.HasPrefix(m.Source, c.StagingDir+"/") {
			return fmt.Errorf("uploads.mappings[%d]: source must be unique and outside the staging directory", i)
		}
		for previous := range seen {
			if strings.HasPrefix(m.Source, previous+"/") || strings.HasPrefix(previous, m.Source+"/") {
				return fmt.Errorf("upload source mappings must not overlap")
			}
		}
		seen[m.Source] = true
		if !uploadRemoteName.MatchString(m.Remote) || len(m.Accounts) > 32 || len(m.Exclude) > 32 {
			return fmt.Errorf("uploads.mappings[%d]: invalid remote, service accounts or exclusions", i)
		}
		if err := validateAccountAliases(m.Remote, m.Accounts); err != nil {
			return fmt.Errorf("uploads.mappings[%d]: %w", i, err)
		}
		if m.Destination != "" {
			if !filepath.IsLocal(m.Destination) || HasControlChars(m.Destination) || strings.ContainsAny(m.Destination, `:\`) {
				return fmt.Errorf("uploads.mappings[%d]: destination must be a relative remote path", i)
			}
			m.Destination = path.Clean(m.Destination)
		}
		if m.VerifiedRemoteMount != "" {
			m.VerifiedRemoteMount, err = lockedUploadDirectory(m.VerifiedRemoteMount)
			if err != nil || m.VerifiedRemoteMount == m.Source || strings.HasPrefix(m.VerifiedRemoteMount, m.Source+"/") || strings.HasPrefix(m.Source, m.VerifiedRemoteMount+"/") {
				return fmt.Errorf("uploads.mappings[%d]: verified remote mount must be separate from the local source", i)
			}
		}
		for _, pattern := range m.Exclude {
			if _, err := path.Match(pattern, ""); err != nil {
				return fmt.Errorf("uploads.mappings[%d]: invalid exclusion pattern", i)
			}
		}
	}
	if len(c.DownloadClients) > 8 {
		return fmt.Errorf("uploads.download_clients supports up to 8 clients")
	}
	clientNames := map[string]bool{}
	clientURLs := map[string]bool{}
	for i := range c.DownloadClients {
		client := &c.DownloadClients[i]
		if !uploadRemoteName.MatchString(client.Name) || clientNames[client.Name] {
			return fmt.Errorf("uploads.download_clients: client names must be unique")
		}
		switch client.Kind {
		case "qbittorrent", "sabnzbd", "transmission", "deluge":
		default:
			return fmt.Errorf("uploads.download_clients[%d]: unsupported client kind", i)
		}
		if HasControlChars(client.Username) || ((client.Kind == "transmission") && strings.TrimSpace(client.Username) == "") {
			return fmt.Errorf("uploads.download_clients[%d]: invalid or missing client username", i)
		}
		client.URL, err = ValidateHTTPURL(client.URL, false)
		if err != nil || clientURLs[client.URL] || client.URL == c.RcloneURL {
			return fmt.Errorf("uploads.download_clients[%d]: invalid or duplicate URL", i)
		}
		client.SecretFile, err = lockedUploadDirectory(client.SecretFile)
		if err != nil {
			return fmt.Errorf("uploads.download_clients[%d]: %w", i, err)
		}
		clientNames[client.Name], clientURLs[client.URL] = true, true
	}
	if c.StallTimeoutSeconds < 0 || c.StallTimeoutSeconds > 86400 || c.QuotaCooldownMinutes < 0 || c.QuotaCooldownMinutes > 43200 {
		return fmt.Errorf("uploads timeout or cooldown is out of range")
	}
	if c.QuotaCooldownMinutes == 0 {
		c.QuotaCooldownMinutes = 1440
	}
	if c.AccountErrorCooldownMinutes == 0 {
		c.AccountErrorCooldownMinutes = 60
	}
	if c.RequestCooldownSeconds == 0 {
		c.RequestCooldownSeconds = 60
	}
	if c.AccountErrorCooldownMinutes < 1 || c.AccountErrorCooldownMinutes > 43200 || c.RequestCooldownSeconds < 1 || c.RequestCooldownSeconds > 3600 {
		return fmt.Errorf("uploads account or request cooldown is out of range")
	}
	if c.MaxAttempts == 0 {
		c.MaxAttempts = 6
	}
	if err := ValidateTransferLimits(c.MinAgeSeconds, c.MaxAttempts, c.Hours, c.StreamLimits); err != nil {
		return err
	}
	return c.validateMaintenance()
}

func ValidateTransferLimits(minAge, attempts int, hours *UploadHours, limits []UploadRate) error {
	if minAge < 0 || minAge > 86400 || attempts < 1 || attempts > 20 {
		return fmt.Errorf("uploads minimum age or retry limit is out of range")
	}
	if hours != nil && (hours.From < 0 || hours.From > 23 || hours.Until < 0 || hours.Until > 23 || hours.From == hours.Until) {
		return fmt.Errorf("uploads.active_hours requires distinct hours from 0 to 23")
	}
	previous := -1
	if len(limits) > 20 {
		return fmt.Errorf("uploads.stream_limits supports up to 20 tiers")
	}
	for _, rate := range limits {
		if rate.Streams <= previous || rate.UploadKiBps < 0 || rate.UploadKiBps > 1024*1024 || rate.DownloadKiBps < 0 || rate.DownloadKiBps > 1024*1024 || rate.TorrentUploadKiBps < 0 || rate.TorrentUploadKiBps > 1024*1024 {
			return fmt.Errorf("uploads.stream_limits requires ascending stream thresholds and valid speeds")
		}
		previous = rate.Streams
	}
	return nil
}
