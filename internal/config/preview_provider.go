package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

const (
	PreviewProviderPlex = "plex"
	PreviewProviderMPG  = "mpg"
)

// AllMPGCapabilities lists the capabilities that can be offloaded to Media Preview Generator.
// Chapters are intentionally excluded: MPG does not create chapter boundaries.
var AllMPGCapabilities = []string{"previews", "intro", "credits", "loudness"}

// PreviewProviderConfig configures an optional per-server Media Preview Generator
// integration. The default provider is "plex" (disabled / native Plex generation).
type PreviewProviderConfig struct {
	Provider          string        `json:"provider"`
	URL               string        `json:"url"`
	Token             string        `json:"token,omitempty"`
	HasToken          bool          `json:"has_token,omitempty"`
	SSLVerify         bool          `json:"ssl_verify"`
	ServerID          string        `json:"server_id"`
	MediaRoot         string        `json:"media_root"`
	Capabilities      []string      `json:"capabilities"`
	PathMappings      []PathMapping `json:"path_mappings"`
	ExcludedLibraries []string      `json:"excluded_libraries"`
}

func DefaultPreviewProviderConfig() PreviewProviderConfig {
	return PreviewProviderConfig{
		Provider:          PreviewProviderPlex,
		SSLVerify:         true,
		Capabilities:      []string{"previews"},
		PathMappings:      []PathMapping{},
		ExcludedLibraries: []string{},
	}
}

func (c *PreviewProviderConfig) Enabled() bool {
	return c != nil && strings.EqualFold(strings.TrimSpace(c.Provider), PreviewProviderMPG)
}

func (c *PreviewProviderConfig) EnabledForLibrary(library string) bool {
	if !c.Enabled() {
		return false
	}
	for _, ex := range c.ExcludedLibraries {
		if strings.EqualFold(strings.TrimSpace(ex), strings.TrimSpace(library)) {
			return false
		}
	}
	return true
}

func (c *PreviewProviderConfig) EnabledForCapability(library, capability string) bool {
	if !c.EnabledForLibrary(library) {
		return false
	}
	caps := c.Capabilities
	if len(caps) == 0 {
		return capability == "previews"
	}
	return slices.Contains(caps, capability)
}

func (c *PreviewProviderConfig) Validate() error {
	if c == nil {
		return nil
	}
	prov := strings.ToLower(strings.TrimSpace(c.Provider))
	if prov == "" {
		prov = PreviewProviderPlex
	}
	c.Provider = prov
	c.URL = strings.TrimRight(strings.TrimSpace(c.URL), "/")
	c.Token = strings.TrimSpace(c.Token)
	c.ServerID = SanitizeText(c.ServerID, 128)
	c.MediaRoot = strings.TrimSpace(c.MediaRoot)
	c.ExcludedLibraries = SanitizeStringSlice(c.ExcludedLibraries, 256, 256)
	var cleanCaps []string
	seenCaps := map[string]bool{}
	for _, rawCap := range c.Capabilities {
		capName := strings.ToLower(strings.TrimSpace(rawCap))
		if slices.Contains(AllMPGCapabilities, capName) && !seenCaps[capName] {
			seenCaps[capName] = true
			cleanCaps = append(cleanCaps, capName)
		}
	}
	if len(cleanCaps) == 0 {
		cleanCaps = []string{"previews"}
	}
	c.Capabilities = cleanCaps
	cleanMaps := make([]PathMapping, 0, len(c.PathMappings))
	for _, pm := range c.PathMappings {
		rem := strings.TrimRight(SanitizeText(pm.Remote, 512), "/")
		loc := strings.TrimRight(SanitizeText(pm.Local, 512), "/")
		if rem != "" && loc != "" {
			cleanMaps = append(cleanMaps, PathMapping{Remote: rem, Local: loc})
		}
	}
	c.PathMappings = cleanMaps

	if prov != PreviewProviderPlex && prov != PreviewProviderMPG {
		return fmt.Errorf("invalid preview provider %q", c.Provider)
	}
	if prov == PreviewProviderPlex {
		if c.URL != "" {
			cleanURL, err := ValidateIntegrationURL(c.URL)
			if err != nil {
				return fmt.Errorf("preview provider URL: %w", err)
			}
			c.URL = cleanURL
		}
		return nil
	}
	if c.URL == "" {
		return fmt.Errorf("preview provider URL is required when Media Preview Generator is enabled")
	}
	cleanURL, err := ValidateIntegrationURL(c.URL)
	if err != nil {
		return fmt.Errorf("preview provider URL: %w", err)
	}
	c.URL = cleanURL
	if c.Token == "" {
		return fmt.Errorf("preview provider auth token is required")
	}
	if c.ServerID == "" {
		return fmt.Errorf("preview provider server_id is required")
	}
	if c.MediaRoot == "" || !filepath.IsAbs(c.MediaRoot) {
		return fmt.Errorf("preview provider media_root must be an absolute path")
	}
	c.MediaRoot = filepath.Clean(c.MediaRoot)
	if c.MediaRoot == string(filepath.Separator) {
		return fmt.Errorf("preview provider media_root cannot be filesystem root")
	}
	if slices.Contains(c.ExcludedLibraries, "") {
		c.ExcludedLibraries = slices.DeleteFunc(c.ExcludedLibraries, func(s string) bool { return s == "" })
	}
	return nil
}
