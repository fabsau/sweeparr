package plex

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/media"
)

var libraryPrefToCap = map[string]string{
	// Current Plex Media Server section preference IDs (/library/sections/{key}/prefs)
	"enableLoudnessAnalysis":        "loudness",
	"enableVoiceActivityGeneration": "voice",
	"enableChapterThumbnails":       "chapters",
	"enableIntroMarkerGeneration":   "intro",
	"enableCreditsMarkerGeneration": "credits",
	"enableAdMarkerGeneration":      "ads",
	"enableBIFGeneration":           "previews",
	"enableDeepMediaAnalysis":       "deep_analysis",
	"musicAnalysis":                 "sonic",
	// Legacy / fallback preference IDs
	"enableVoiceActivity":      "voice",
	"enableIntroDetection":     "intro",
	"enableCreditsDetection":   "credits",
	"enableAdDetection":        "ads",
	"enableSonicAnalysis":      "sonic",
	"musicAnalysisBehavior":    "sonic",
	"markerGenerationBehavior": "intro",
	"creditsDetectionBehavior": "credits",
	"voiceActivityBehavior":    "voice",
	"chapterThumbnailBehavior": "chapters",
	"videoPreviewBehavior":     "previews",
	"adDetectionBehavior":      "ads",
}

var serverPrefToCap = map[string]string{
	"LoudnessAnalysisBehavior":      "loudness",
	"GenerateVADBehavior":           "voice",
	"GenerateChapterThumbBehavior":  "chapters",
	"GenerateIntroMarkerBehavior":   "intro",
	"GenerateCreditsMarkerBehavior": "credits",
	"GenerateAdMarkerBehavior":      "ads",
	"GenerateBIFBehavior":           "previews",
	"ButlerTaskDeepMediaAnalysis":   "deep_analysis",
	"MusicAnalysisBehavior":         "sonic",
}

type Client struct {
	metadata       metadataQueue
	bulkSlot       chan struct{}
	generationSlot chan struct{}

	baseURL      string
	token        string
	http         *http.Client
	analysisHTTP *http.Client
}

func NewClient(baseURL, token string, sslVerify bool) *Client {
	return newClient(baseURL, token, sslVerify, false)
}

// NewRestrictedClient validates each resolved IP before dialing it, so a DNS
// change cannot redirect a GUI-configured server to a blocked service.
func NewRestrictedClient(baseURL, token string, sslVerify bool) *Client {
	return newClient(baseURL, token, sslVerify, true)
}

func newClient(baseURL, token string, sslVerify, restricted bool) *Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{InsecureSkipVerify: !sslVerify},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
	}
	if restricted {
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			targets, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			lastErr := errors.New("media server resolved to a blocked address")
			for _, target := range targets {
				if config.IsBlockedPlexIP(target.IP) || target.Zone != "" {
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(target.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		}
	}

	analysisTransport := tr.Clone()
	analysisTransport.ResponseHeaderTimeout = 0
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	analysisClient := *client
	analysisClient.Transport = analysisTransport
	return &Client{
		bulkSlot: make(chan struct{}, 1), generationSlot: make(chan struct{}, 1), baseURL: strings.TrimRight(baseURL, "/"),
		token:        strings.TrimSpace(token),
		http:         client,
		analysisHTTP: &analysisClient,
	}
}

func (c *Client) sanitizeErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s", config.RedactSecret(err.Error(), c.token))
}

func (c *Client) Kind() string { return "plex" }

func (c *Client) doJSON(ctx context.Context, method, path string, out any) (int, error) {
	if method == http.MethodGet && (strings.HasPrefix(path, "/library/metadata/") || strings.Contains(path, "/all?")) {
		release, err := c.metadata.acquire(ctx)
		if err != nil {
			return 0, err
		}
		defer release()
	}
	maxAttempts := 1
	if method == http.MethodGet {
		maxAttempts = 2 // Retry transient network/5xx errors on slow or flaky links
	}
	var lastStatus int
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(attempt) * 750 * time.Millisecond
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(backoff):
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
		if err != nil {
			return 0, c.sanitizeErr(err)
		}
		req.Header.Set("X-Plex-Token", c.token)
		req.Header.Set("Accept", "application/json")
		client := c.http
		if method == http.MethodPut && c.analysisHTTP != nil {
			client = c.analysisHTTP
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			lastErr = c.sanitizeErr(err)
			continue
		}
		if resp.StatusCode >= 502 && resp.StatusCode <= 504 && attempt+1 < maxAttempts {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			lastStatus = resp.StatusCode
			lastErr = fmt.Errorf("plex HTTP %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode >= 300 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			return resp.StatusCode, fmt.Errorf("plex HTTP %d: %s", resp.StatusCode, config.RedactSecret(strings.TrimSpace(string(b)), c.token))
		}
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				_ = resp.Body.Close()
				return resp.StatusCode, c.sanitizeErr(err)
			}
		}
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
	return lastStatus, lastErr
}

func (c *Client) Identity(ctx context.Context) (media.ServerIdentity, error) {
	var raw struct {
		MediaContainer struct {
			FriendlyName string `json:"friendlyName"`
			Version      string `json:"version"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/", &raw); err != nil {
		return media.ServerIdentity{}, err
	}
	return media.ServerIdentity{
		FriendlyName: raw.MediaContainer.FriendlyName,
		Version:      raw.MediaContainer.Version,
	}, nil
}

func (c *Client) Sections(ctx context.Context) ([]media.Section, error) {
	var raw struct {
		MediaContainer struct {
			Directory []struct {
				Key      string `json:"key"`
				Title    string `json:"title"`
				Type     string `json:"type"`
				Location []struct {
					Path string `json:"path"`
				} `json:"Location"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/library/sections", &raw); err != nil {
		return nil, err
	}
	out := make([]media.Section, 0, len(raw.MediaContainer.Directory))
	for _, d := range raw.MediaContainer.Directory {
		if d.Type == "movie" || d.Type == "show" || d.Type == "artist" {
			locs := make([]string, 0, len(d.Location))
			for _, l := range d.Location {
				if p := strings.TrimSpace(l.Path); p != "" {
					locs = append(locs, p)
				}
			}
			out = append(out, media.Section{Key: d.Key, Title: d.Title, Type: d.Type, Locations: locs})
		}
	}
	return out, nil
}

// RefreshSectionPath triggers a targeted Plex library scan for a specific directory path
// (GET /library/sections/{sectionKey}/refresh?path=...), replicating Autoscan/Autopulse behavior.
func (c *Client) RefreshSectionPath(ctx context.Context, sectionKey, dirPath string) error {
	endpoint := "/library/sections/" + url.PathEscape(sectionKey) + "/refresh"
	if p := strings.TrimSpace(dirPath); p != "" {
		endpoint += "?path=" + url.QueryEscape(p)
	}
	_, err := c.doJSON(ctx, http.MethodGet, endpoint, nil)
	return err
}

// LibraryCapModes returns per-capability Plex settings for a section:
// "disabled", "recorded_only" (e.g. ad detection set to recorded/DVR items only), or "all".
func (c *Client) LibraryCapModes(ctx context.Context, sectionKey string) (map[string]string, error) {
	var raw struct {
		MediaContainer struct {
			Setting []struct {
				ID    string `json:"id"`
				Value any    `json:"value"`
			} `json:"Setting"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/library/sections/"+sectionKey+"/prefs", &raw); err != nil {
		return nil, err
	}
	modes := make(map[string]string)
	hasAdPref := false
	for _, s := range raw.MediaContainer.Setting {
		if s.ID == "enableAdMarkerGeneration" || s.ID == "enableAdDetection" || s.ID == "adDetectionBehavior" {
			hasAdPref = true
		}
		capName, ok := libraryPrefToCap[s.ID]
		if !ok {
			continue
		}
		val := strings.ToLower(strings.TrimSpace(fmt.Sprint(s.Value)))
		if capName == "ads" {
			switch val {
			case "", "0", "false", "never":
				modes[capName] = "disabled"
			case "1", "recorded", "dvr":
				modes[capName] = "recorded_only"
			default:
				modes[capName] = "all"
			}
			continue
		}
		if val == "0" || val == "false" || val == "never" {
			modes[capName] = "disabled"
		} else if modes[capName] != "disabled" {
			modes[capName] = "all"
		}
	}
	if !hasAdPref {
		modes["ads"] = "disabled"
	}
	// Also inspect global server preferences (/:/prefs) for server-wide disabled capabilities (e.g. GenerateIntroMarkerBehavior="never").
	var srvRaw struct {
		MediaContainer struct {
			Setting []struct {
				ID    string `json:"id"`
				Value any    `json:"value"`
			} `json:"Setting"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/:/prefs", &srvRaw); err == nil {
		for _, s := range srvRaw.MediaContainer.Setting {
			if capName, ok := serverPrefToCap[s.ID]; ok {
				val := strings.ToLower(strings.TrimSpace(fmt.Sprint(s.Value)))
				if val == "0" || val == "false" || val == "never" {
					modes[capName] = "disabled"
				}
			}
		}
	}
	return modes, nil
}

func (c *Client) LibraryDisabledCaps(ctx context.Context, sectionKey string) ([]string, error) {
	modes, err := c.LibraryCapModes(ctx, sectionKey)
	if err != nil {
		return nil, err
	}
	disabled := make([]string, 0)
	for capName, mode := range modes {
		if mode == "disabled" {
			disabled = append(disabled, capName)
		}
	}
	return disabled, nil
}

func (c *Client) ListSectionItems(ctx context.Context, sec media.Section, start, size int) ([]db.MediaItem, int, error) {
	return c.listSectionItems(ctx, sec, start, size, true)
}

func (c *Client) ListRecentSectionItems(ctx context.Context, sec media.Section, start, size int) ([]db.MediaItem, int, error) {
	return c.listSectionItems(ctx, sec, start, size, false)
}

func (c *Client) listSectionItems(ctx context.Context, sec media.Section, start, size int, hydrate bool) ([]db.MediaItem, int, error) {
	if hydrate {
		ctx = context.WithValue(ctx, queueKey{}, catalog)
		select {
		case c.bulkSlot <- struct{}{}:
			defer func() { <-c.bulkSlot }()
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
		size = min(size, 100)
	} else {
		ctx = context.WithValue(ctx, queueKey{}, discovery)
	}
	typeFilter := "1"
	switch sec.Type {
	case "show":
		typeFilter = "4" // episodes
	case "artist":
		typeFilter = "10" // tracks
	}
	path := fmt.Sprintf("/library/sections/%s/all?type=%s&includeChapters=1&includeMarkers=1&includeBandwidths=1&X-Plex-Container-Start=%d&X-Plex-Container-Size=%d",
		sec.Key, typeFilter, start, size)
	if !hydrate {
		path += "&sort=updatedAt:desc"
	}
	var raw struct {
		MediaContainer struct {
			TotalSize int            `json:"totalSize"`
			Size      int            `json:"size"`
			Metadata  []plexMetadata `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, path, &raw); err != nil {
		return nil, 0, err
	}
	tot := raw.MediaContainer.TotalSize
	if tot == 0 {
		tot = raw.MediaContainer.Size
	}
	metaList := raw.MediaContainer.Metadata
	// Bulk pages omit evidence. Never overwrite verified results with a
	// partial response or advance pagination by the number of hydrated rows.
	if hydrate {
		for start := 0; start < len(metaList); start += 25 {
			batch := metaList[start:min(start+25, len(metaList))]
			if err := c.hydrateMetadata(ctx, batch); err != nil {
				return nil, 0, err
			}
		}
	}
	out := make([]db.MediaItem, 0, len(metaList))
	for _, m := range metaList {
		out = append(out, m.toMediaItem(sec.Title))
	}
	return out, tot, nil
}

func (c *Client) hydrateMetadata(ctx context.Context, batch []plexMetadata) error {
	keys := make([]string, len(batch))
	for i, m := range batch {
		keys[i] = string(m.RatingKey)
		if keys[i] == "" || strings.ContainsAny(keys[i], "/,?#") {
			return errors.New("invalid Plex rating key")
		}
	}
	var raw struct {
		MediaContainer struct{ Metadata []plexMetadata }
	}
	status, err := c.doJSON(ctx, http.MethodGet, "/library/metadata/"+strings.Join(keys, ",")+"?includeChapters=1&includeMarkers=1&includeBandwidths=1", &raw)
	if err != nil {
		if len(batch) > 1 && (status == 414 || status == 413 || status == 400) {
			mid := len(batch) / 2
			if err := c.hydrateMetadata(ctx, batch[:mid]); err != nil {
				return err
			}
			return c.hydrateMetadata(ctx, batch[mid:])
		}
		return fmt.Errorf("Plex metadata batch (%d items): %w", len(batch), err)
	}
	byKey := make(map[string]plexMetadata, len(batch))
	for _, m := range raw.MediaContainer.Metadata {
		byKey[string(m.RatingKey)] = m
	}
	for i, key := range keys {
		m, ok := byKey[key]
		if !ok {
			return fmt.Errorf("incomplete Plex metadata batch: missing rating key %s", key)
		}
		batch[i] = m
	}
	return nil
}

const (
	maxChapterImgBytes  = 2 << 20         // 2 MiB max encoded thumbnail response
	maxChapterImgDim    = 4096            // max width or height before full decode
	maxChapterImgPixels = 8 * 1024 * 1024 // 8 megapixels max decoded pixel count
	chapterImgTimeout   = 10 * time.Second
)

type chapterImageIdentity struct {
	mediaID      int
	chapterIndex int
}

// isValidChapterImageBytes validates encoded bounds, dimensions, pixel count,
// and full decodability for supported chapter thumbnail formats (JPEG, PNG, WebP).
func isValidChapterImageBytes(b []byte) bool {
	if len(b) < 12 || len(b) > maxChapterImgBytes {
		return false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return false
	}
	switch format {
	case "jpeg", "png", "webp":
	default:
		return false
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxChapterImgDim || cfg.Height > maxChapterImgDim {
		return false
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxChapterImgPixels {
		return false
	}
	// Go's jpeg.Decode can stop once MCUs complete without requiring EOI (FF D9).
	if format == "jpeg" && !bytes.Contains(b[2:], []byte{0xFF, 0xD9}) {
		return false
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(b))
	if err != nil || img == nil || decodedFormat != format {
		return false
	}
	bounds := img.Bounds()
	return bounds.Dx() == cfg.Width && bounds.Dy() == cfg.Height && bounds.Dx() > 0 && bounds.Dy() > 0
}

func parsePositiveStrictInt(s string) (int, bool) {
	if s == "" || s[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

// parseChapterImagePath strictly parses an explicit Plex chapter thumbnail path
// on the configured Plex origin: /library/media/<mediaID>/chapterImages/<index>
// with optional legitimate query string. Rejects off-origin URLs, unrelated
// artwork, traversal, and malformed paths.
func parseChapterImagePath(raw string) (mediaID, chapterIdx int, cleanPath string, ok bool) {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return 0, 0, "", false
	}
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch <= 0x20 || ch == 0x7f || ch == '\\' {
			return 0, 0, "", false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return 0, 0, "", false
	}
	if u.RawPath != "" || strings.Contains(u.Path, "..") {
		return 0, 0, "", false
	}
	segs := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(segs) != 5 || segs[0] != "library" || segs[1] != "media" || segs[3] != "chapterImages" {
		return 0, 0, "", false
	}
	mid, ok := parsePositiveStrictInt(segs[2])
	if !ok {
		return 0, 0, "", false
	}
	idx, ok := parsePositiveStrictInt(segs[4])
	if !ok {
		return 0, 0, "", false
	}
	clean := u.Path
	if u.RawQuery != "" {
		clean += "?" + u.RawQuery
	}
	return mid, idx, clean, true
}

// verifyChapterImage fetches a single chapter thumbnail from the configured Plex
// origin (bounded timeout & size, never following redirects or forwarding
// credentials off-origin).
// Returns (true, nil) for a valid decoded image, (false, nil) for definitive
// absence (404/410, oversized, invalid/truncated bytes), and (false, err) for
// transient/redirect/auth errors.
func (c *Client) verifyChapterImage(ctx context.Context, imgPath string) (bool, error) {
	if !strings.HasPrefix(imgPath, "/") || strings.HasPrefix(imgPath, "//") {
		return false, nil
	}
	base, err := url.Parse(c.baseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return false, errors.New("invalid configured Plex base URL")
	}
	target, err := url.Parse(c.baseURL + imgPath)
	if err != nil || target.Scheme != base.Scheme || target.Host != base.Host {
		return false, nil
	}
	imgCtx, cancel := context.WithTimeout(ctx, chapterImgTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(imgCtx, http.MethodGet, target.String(), nil)
	if err != nil {
		return false, c.sanitizeErr(err)
	}
	req.Header.Set("X-Plex-Token", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, c.sanitizeErr(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return false, nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		// Redirects are rejected so credentials never leave the configured Plex origin.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		return false, fmt.Errorf("plex chapter image redirect HTTP %d", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return false, fmt.Errorf("plex chapter image HTTP %d: %s", resp.StatusCode, config.RedactSecret(strings.TrimSpace(string(b)), c.token))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxChapterImgBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, c.sanitizeErr(err)
	}
	if len(data) > maxChapterImgBytes {
		return false, nil
	}
	return isValidChapterImageBytes(data), nil
}

// verifyChaptersForMedia checks that every chapter on the target Plex Media
// version serves a valid decoded thumbnail image bound to the exact (mediaID,
// chapterIndex), stopping immediately on the first definitive failure or
// transient error and deduplicating only by proven identity within one inspection.
func (c *Client) verifyChaptersForMedia(ctx context.Context, mediaID int, siblingMediaIDs map[int]bool, chapters []plexChapterEntry, cache map[chapterImageIdentity]bool) (bool, error) {
	if mediaID <= 0 || len(chapters) == 0 {
		return false, nil
	}
	seenIndices := make(map[int]bool, len(chapters))
	for _, ch := range chapters {
		if ch.Index <= 0 || seenIndices[ch.Index] {
			return false, nil
		}
		seenIndices[ch.Index] = true

		var imgPath string
		if thumb := strings.TrimSpace(string(ch.Thumb)); thumb != "" {
			pathMediaID, pathChapterIdx, cleanPath, ok := parseChapterImagePath(thumb)
			if !ok || pathChapterIdx != ch.Index {
				return false, nil
			}
			switch {
			case pathMediaID == mediaID:
				imgPath = cleanPath
			case len(siblingMediaIDs) > 1 && siblingMediaIDs[pathMediaID]:
				// Multi-version item where top-level Chapter.Thumb references a sibling
				// version: independently verify this version's canonical chapter endpoint.
				imgPath = fmt.Sprintf("/library/media/%d/chapterImages/%d", mediaID, ch.Index)
			default:
				return false, nil
			}
		} else if strings.TrimSpace(string(ch.Filter)) != "" {
			imgPath = fmt.Sprintf("/library/media/%d/chapterImages/%d", mediaID, ch.Index)
		} else {
			return false, nil
		}

		id := chapterImageIdentity{mediaID: mediaID, chapterIndex: ch.Index}
		if cached, ok := cache[id]; ok {
			if !cached {
				return false, nil
			}
			continue
		}
		ok, err := c.verifyChapterImage(ctx, imgPath)
		if err != nil {
			return false, err
		}
		cache[id] = ok
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func setCapPresence(missing []string, capName string, present bool) []string {
	if present {
		return slices.DeleteFunc(slices.Clone(missing), func(s string) bool { return s == capName })
	}
	if !slices.Contains(missing, capName) {
		return append(slices.Clone(missing), capName)
	}
	return missing
}

func (c *Client) InspectItem(ctx context.Context, ratingKey, library string) (*db.MediaItem, error) {
	return c.InspectItemWithOptions(ctx, ratingKey, library, media.InspectOptions{VerifyChapters: true})
}

func (c *Client) InspectItemWithOptions(ctx context.Context, ratingKey, library string, opts media.InspectOptions) (*db.MediaItem, error) {
	path := fmt.Sprintf("/library/metadata/%s?includeChapters=1&includeMarkers=1&includeBandwidths=1", ratingKey)
	var raw struct {
		MediaContainer struct {
			Metadata []plexMetadata `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, path, &raw); err != nil {
		return nil, err
	}
	if len(raw.MediaContainer.Metadata) != 1 || string(raw.MediaContainer.Metadata[0].RatingKey) != ratingKey {
		return nil, fmt.Errorf("metadata %s not found", ratingKey)
	}
	metadata := raw.MediaContainer.Metadata[0]
	it := metadata.toMediaItem(library)
	imgCache := map[chapterImageIdentity]bool{}
	isVideo := metadata.Type == "movie" || metadata.Type == "episode"
	siblingMediaIDs := make(map[int]bool, len(metadata.Media))
	for _, med := range metadata.Media {
		if med.ID > 0 {
			siblingMediaIDs[med.ID] = true
		}
	}

	if isVideo && len(metadata.Media) == 1 {
		chapOK := false
		if opts.VerifyChapters {
			var err error
			chapOK, err = c.verifyChaptersForMedia(ctx, metadata.Media[0].ID, siblingMediaIDs, metadata.Chapter, imgCache)
			if err != nil {
				return nil, err
			}
		}
		it.Missing = setCapPresence(it.Missing, "chapters", chapOK)
		if len(it.Missing) == 0 {
			it.Status = "complete"
		} else {
			it.Status = "pending"
		}
	}

	if len(it.FileParts) > 1 {
		it.VersionMissing = make(map[string][]string)
		allMediaChaptersOK := isVideo && opts.VerifyChapters && len(metadata.Media) > 0
		for _, med := range metadata.Media {
			medChapOK := false
			if isVideo && opts.VerifyChapters {
				shouldVerify := opts.TargetPartMatcher == nil
				if !shouldVerify {
					for _, part := range med.Part {
						if opts.TargetPartMatcher(db.MediaFilePart{Path: part.File, Key: part.Key, Size: part.Size}) {
							shouldVerify = true
							break
						}
					}
				}
				if shouldVerify {
					var err error
					medChapOK, err = c.verifyChaptersForMedia(ctx, med.ID, siblingMediaIDs, metadata.Chapter, imgCache)
					if err != nil {
						return nil, err
					}
				}
				if !medChapOK {
					allMediaChaptersOK = false
				}
			}
			for j, part := range med.Part {
				if part.Key == "" {
					continue
				}
				scoped := metadata
				scopedMedia := med
				scopedMedia.Part = med.Part[j : j+1]
				scoped.Media = []plexMediaEntry{scopedMedia}
				// Top-level markers, chapters and analysis flags do not identify a file.
				scoped.Marker = nil
				scoped.Chapter = nil
				scoped.ChapterSource = ""
				scoped.LoudnessAnalysisVersion = ""
				scoped.MusicAnalysisVersion = ""
				partMissing := scoped.toMediaItem(library).Missing
				if isVideo {
					partMissing = setCapPresence(partMissing, "chapters", medChapOK)
				}
				it.VersionMissing[part.Key] = partMissing
			}
		}
		if isVideo {
			it.Missing = setCapPresence(it.Missing, "chapters", allMediaChaptersOK)
			if len(it.Missing) == 0 {
				it.Status = "complete"
			} else {
				it.Status = "pending"
			}
		}
	}
	return &it, nil
}

func (c *Client) TriggerAnalyze(ctx context.Context, ratingKey string, triggers []string) (int, error) {
	select {
	case c.generationSlot <- struct{}{}:
		defer func() { <-c.generationSlot }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	trigSet := make(map[string]bool, len(triggers))
	for _, t := range triggers {
		trigSet[strings.TrimSpace(t)] = true
	}
	if len(trigSet) == 0 {
		trigSet["analyze"] = true
	}

	// Run targeted jobs before deep analysis, which can hold the PUT open while Plex reads the file.
	endpoints := []struct{ trigger, endpoint string }{
		{"voice", "voiceActivity?manual=1"},
		{"loudness", "analyzeLoudness?manual=1"},
		{"chapter_thumbs", "chapterThumbs?manual=1"},
		{"metadata", "analyze"},
		{"intros", "intro"},
		{"credits", "credits?manual=1"},
		{"previews", "index"},
		{"previews_force", "index?force=1"},
		{"ads", "addetect"},
		{"analyze", "analyze?deep=1"},
	}
	var failures []error
	lastStatus := http.StatusOK
	for _, call := range endpoints {
		if !trigSet[call.trigger] {
			continue
		}
		status, err := c.doJSON(ctx, http.MethodPut, "/library/metadata/"+url.PathEscape(ratingKey)+"/"+call.endpoint, nil)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", call.trigger, err))
			if ctx.Err() != nil {
				break
			}
		}
		lastStatus = status
	}
	return lastStatus, errors.Join(failures...)
}

func (c *Client) Activities(ctx context.Context) ([]media.ActivityInfo, error) {
	var raw struct {
		MediaContainer struct {
			Activity []struct {
				UUID        string  `json:"uuid"`
				Type        string  `json:"type"`
				Title       string  `json:"title"`
				Subtitle    string  `json:"subtitle"`
				Progress    float64 `json:"progress"`
				Cancellable bool    `json:"cancellable"`
			} `json:"Activity"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/activities", &raw); err != nil {
		return nil, err
	}
	out := make([]media.ActivityInfo, 0, len(raw.MediaContainer.Activity))
	for _, a := range raw.MediaContainer.Activity {
		out = append(out, media.ActivityInfo{
			UUID:        a.UUID,
			Type:        a.Type,
			Title:       a.Title,
			Subtitle:    a.Subtitle,
			Progress:    a.Progress,
			Cancellable: a.Cancellable,
		})
	}
	return out, nil
}

func (c *Client) CancelActivity(ctx context.Context, uuid string) error {
	_, err := c.doJSON(ctx, http.MethodDelete, "/activities/"+uuid, nil)
	return err
}

func (c *Client) CheckServerSettings(ctx context.Context) ([]media.SettingsCheckRow, error) {
	var raw struct {
		MediaContainer struct {
			Setting []struct {
				ID    string `json:"id"`
				Value any    `json:"value"`
			} `json:"Setting"`
		} `json:"MediaContainer"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/:/prefs", &raw); err != nil {
		return nil, err
	}
	prefs := map[string]string{}
	for _, s := range raw.MediaContainer.Setting {
		prefs[s.ID] = strings.TrimSpace(fmt.Sprint(s.Value))
	}
	deep := prefs["ButlerTaskDeepMediaAnalysis"]
	upgrade := prefs["ButlerTaskUpgradeMediaAnalysis"]
	deepOK := deep == "true" || deep == "1"
	upgradeOK := upgrade == "false" || upgrade == "0" || upgrade == ""

	checkBehavior := func(id, label, okMsg, warnMsg string) media.SettingsCheckRow {
		val := strings.ToLower(prefs[id])
		ok := val != "" && val != "never" && val != "0" && val != "false"
		rec := okMsg
		if !ok {
			rec = warnMsg
		}
		return media.SettingsCheckRow{
			ID:             id,
			Label:          label,
			Value:          valOrUnset(prefs[id]),
			Status:         boolStatus(ok),
			Recommendation: rec,
		}
	}

	rows := []media.SettingsCheckRow{
		{
			ID:     "ButlerTaskDeepMediaAnalysis",
			Label:  "Perform extensive media analysis during maintenance (Deep Analysis)",
			Value:  valOrUnset(deep),
			Status: boolStatus(deepOK),
			Recommendation: func() string {
				if deepOK {
					return "Enabled — server computes bitrate peaks during scheduled maintenance."
				}
				return "Turn ON so the server computes Deep Media Analysis bitrate peaks during maintenance."
			}(),
		},
		{
			ID:     "ButlerTaskUpgradeMediaAnalysis",
			Label:  "Upgrade media analysis during maintenance",
			Value:  valOrUnset(upgrade),
			Status: boolStatus(upgradeOK),
			Recommendation: func() string {
				if upgradeOK {
					return "Disabled — avoids redundant re-scans of unchanged media."
				}
				return "Turn OFF to avoid redundant maintenance re-scans of unchanged files."
			}(),
		},
		checkBehavior("GenerateIntroMarkerBehavior", "Generate intro video markers", "Enabled — intro detection runs on scheduled/added episodes.", "Set to 'scheduled' or 'as a scheduled task and when media is added'."),
		checkBehavior("GenerateCreditsMarkerBehavior", "Generate credits video markers", "Enabled — credits detection runs on movies and episodes.", "Set to 'scheduled' or 'as a scheduled task and when media is added'."),
		checkBehavior("GenerateVADBehavior", "Generate voice activity data", "Enabled — voice activity detection runs on video audio streams.", "Set to 'scheduled' or 'as a scheduled task and when media is added'."),
		checkBehavior("GenerateChapterThumbBehavior", "Generate chapter thumbnails", "Enabled — chapter thumbnails are generated for video items.", "Enable if you want Sweeparr to track chapter thumbnails."),
		checkBehavior("LoudnessAnalysisBehavior", "Analyze audio tracks for loudness", "Enabled — audio loudness/gain normalization data is computed.", "Set to 'scheduled' or 'as a scheduled task and when media is added'."),
		checkBehavior("MusicAnalysisBehavior", "Analyze audio tracks for sonic features", "Enabled — sonic analysis runs on music libraries.", "Enable if you use Plexamp / Sonic Analysis."),
		checkBehavior("GenerateBIFBehavior", "Generate video preview thumbnails", "Enabled — seek-bar BIF preview thumbnails are generated.", "Optional: enable if you want seek-bar video previews."),
	}
	if startH, endH := prefs["ButlerStartHour"], prefs["ButlerEndHour"]; startH != "" || endH != "" {
		rows = append(rows, media.SettingsCheckRow{
			ID:             "ButlerWindow",
			Label:          "Scheduled maintenance window (Butler hours)",
			Value:          fmt.Sprintf("%s:00 – %s:00", valOrUnset(startH), valOrUnset(endH)),
			Status:         "ok",
			Recommendation: "Ensure Quiet Hours in Sweeparr do not conflict if you rely on Butler maintenance.",
		})
	}
	return rows, nil
}

func (c *Client) FetchThumb(ctx context.Context, path string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("X-Plex-Token", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", c.sanitizeErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("thumb HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return nil, "", err
	}
	ctype := strings.Split(resp.Header.Get("Content-Type"), ";")[0]
	if !strings.HasPrefix(ctype, "image/") {
		ctype = "image/jpeg"
	}
	return body, ctype, nil
}
