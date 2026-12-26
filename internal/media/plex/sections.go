package plex

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/fabsau/sweeparr/internal/media"
)

func (c *Client) Sections(ctx context.Context) ([]media.Section, error) {
	var raw struct {
		MediaContainer struct {
			Size      *int `json:"size"`
			TotalSize *int `json:"totalSize"`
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
	mc := raw.MediaContainer
	if (mc.Size == nil && mc.TotalSize == nil && len(mc.Directory) == 0) || (mc.Size != nil && *mc.Size != len(mc.Directory)) || (mc.TotalSize != nil && *mc.TotalSize != len(mc.Directory)) {
		return nil, errors.New("incomplete Plex section list")
	}
	seen := map[string]bool{}
	titles := map[string]bool{}
	out := make([]media.Section, 0, len(raw.MediaContainer.Directory))
	for _, d := range raw.MediaContainer.Directory {
		if strings.TrimSpace(d.Key) == "" || strings.TrimSpace(d.Type) == "" || strings.TrimSpace(d.Title) == "" || seen[d.Key] {
			return nil, errors.New("invalid Plex section identity")
		}
		seen[d.Key] = true
		if d.Type == "movie" || d.Type == "show" || d.Type == "artist" {
			if titles[d.Title] {
				return nil, errors.New("duplicate Plex library title")
			}
			titles[d.Title] = true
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
