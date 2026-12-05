package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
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

// These are canonical main RC option names, not CLI flag names. Unknown
// fields are silently ignored by rclone, so accepting arbitrary keys is unsafe.
var operationOptions = map[string]string{
	"Transfers": "integer", "Checkers": "integer", "LowLevelRetries": "integer",
	"MultiThreadStreams": "integer", "MaxBacklog": "integer",
	"BufferSize": "size", "MultiThreadChunkSize": "size", "MultiThreadCutoff": "size", "MultiThreadWriteBufferSize": "size",
	"UseListR": "boolean", "CheckFirst": "boolean", "NoTraverse": "boolean", "ServerSideAcrossConfigs": "boolean",
	"OrderBy": "text",
}

func RcloneOptionTypes() map[string]string { return maps.Clone(operationOptions) }

func ValidateRcloneOptions(options RcloneOptions) error {
	if len(options) > 32 {
		return fmt.Errorf("at most 32 rclone options are supported")
	}
	for name, value := range options {
		kind, ok := operationOptions[name]
		if !ok {
			return fmt.Errorf("rclone option %q is unsupported; use a documented main RC performance option (UseListR, not FastList)", name)
		}
		switch kind {
		case "boolean":
			if _, ok := value.(bool); !ok {
				return fmt.Errorf("rclone option %q requires a boolean", name)
			}
		case "text", "size":
			switch v := value.(type) {
			case string:
				if strings.TrimSpace(v) == "" || len(v) > 256 || HasControlChars(v) {
					return fmt.Errorf("invalid rclone option %q", name)
				}
			default:
				if kind == "text" || !validOperationNumber(value, true) {
					return fmt.Errorf("rclone option %q requires text or a nonnegative number", name)
				}
			}
		default:
			if !validOperationNumber(value, kind == "integer") {
				return fmt.Errorf("rclone option %q requires a nonnegative %s", name, kind)
			}
			if (name == "Transfers" || name == "Checkers" || name == "LowLevelRetries") && operationNumber(value) < 1 {
				return fmt.Errorf("rclone option %q must be at least 1", name)
			}
		}
	}

	return nil
}

func operationNumber(value any) float64 {
	switch v := value.(type) {
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case float64:
		return v
	case json.Number:
		n, _ := v.Float64()
		return n
	}
	return 0
}

func validOperationNumber(value any, integer bool) bool {
	var n float64
	switch v := value.(type) {
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	case float64:
		n = v
	case json.Number:
		var err error
		n, err = v.Float64()
		if err != nil {
			return false
		}
	default:
		return false
	}
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= 1e12 && (!integer || math.Trunc(n) == n)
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
