package config

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// RcloneOptions are per-operation global RC options. Credentials and backend
// definitions remain in the configured rclone service, never in browser policy.
type RcloneOptions map[string]any

type UploadErrorRule struct {
	Pattern         string `yaml:"pattern" json:"pattern"`
	Count           int    `yaml:"count" json:"count"`
	WindowSeconds   int    `yaml:"window_seconds" json:"window_seconds"`
	CooldownMinutes int    `yaml:"cooldown_minutes" json:"cooldown_minutes"`
}

var rcloneOptionName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

func ValidateRcloneOptions(options RcloneOptions) error {
	if len(options) > 32 {
		return fmt.Errorf("at most 32 rclone options are supported")
	}
	for name, value := range options {
		lower := strings.ToLower(name)
		if !rcloneOptionName.MatchString(name) || strings.Contains(lower, "dump") || strings.Contains(lower, "password") || strings.Contains(lower, "token") || strings.Contains(lower, "header") || strings.Contains(lower, "secret") || strings.Contains(lower, "config") || strings.Contains(lower, "logfile") {
			return fmt.Errorf("rclone option %q is not an allowed operation option", name)
		}
		switch v := value.(type) {
		case bool:
		case string:
			if len(v) > 256 || HasControlChars(v) {
				return fmt.Errorf("invalid rclone option %q", name)
			}
		case int, int64, json.Number:
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e12 {
				return fmt.Errorf("invalid rclone number %q", name)
			}
		default:
			return fmt.Errorf("rclone option %q must be text, a number or a boolean", name)
		}
		// Verification and deletion constraints are controlled by the engine.
		switch lower {
		case "sizeonly", "ignoresize", "checksum", "immutable", "dryrun", "maxdelete", "ignoreerrors", "ignorechecksum", "ignoreexisting", "ignoretimes", "nocheckdest", "localnocheckupdated":
			return fmt.Errorf("rclone option %q is controlled by transfer safety policy", name)
		}
	}
	return nil
}

func ValidateUploadRules(rules []UploadErrorRule) error {
	if len(rules) > 16 {
		return fmt.Errorf("at most 16 error rules are supported")
	}
	for _, rule := range rules {
		if strings.TrimSpace(rule.Pattern) == "" || len(rule.Pattern) > 256 || HasControlChars(rule.Pattern) || rule.Count < 1 || rule.Count > 100 || rule.WindowSeconds < 1 || rule.WindowSeconds > 86400 || rule.CooldownMinutes < 1 || rule.CooldownMinutes > 43200 {
			return fmt.Errorf("error rules require a pattern, 1–100 occurrences, a 1–86400 second window and a 1–43200 minute cooldown")
		}
	}
	return nil
}
