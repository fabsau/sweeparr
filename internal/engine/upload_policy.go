package engine

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

type uploadRuleWindow struct {
	started time.Time
	count   int
}

// Only the upload loop uses these counters. Cooldowns themselves persist in DB.
func (w *ServerWorker) ruleCooldown(remote, detail string, rules []config.UploadErrorRule, now time.Time) time.Time {
	if w.uploadRuleWindows == nil {
		w.uploadRuleWindows = map[string]uploadRuleWindow{}
	}
	for index, rule := range rules {
		if !strings.Contains(strings.ToLower(detail), strings.ToLower(rule.Pattern)) {
			continue
		}
		key := fmt.Sprintf("%s:%d:%s", remote, index, rule.Pattern)
		window := w.uploadRuleWindows[key]
		if window.started.IsZero() || now.Sub(window.started) >= time.Duration(rule.WindowSeconds)*time.Second {
			window = uploadRuleWindow{started: now}
		}
		window.count++
		if window.count >= rule.Count {
			delete(w.uploadRuleWindows, key)
			return now.Add(time.Duration(rule.CooldownMinutes) * time.Minute)
		}
		if _, exists := w.uploadRuleWindows[key]; exists || len(w.uploadRuleWindows) < 512 {
			w.uploadRuleWindows[key] = window
		}
	}
	return time.Time{}
}

// Support rclone-style ** across directory boundaries without regular-expression
// expansion or unbounded backtracking. The path.Match segment grammar stays intact.
func matchUploadPattern(pattern, name string) bool {
	patterns, names := strings.Split(pattern, "/"), strings.Split(name, "/")
	memo := map[[2]int]bool{}
	visited := map[[2]int]bool{}
	var match func(int, int) bool
	match = func(p, n int) bool {
		key := [2]int{p, n}
		if visited[key] {
			return memo[key]
		}
		visited[key] = true
		result := false
		if p == len(patterns) {
			result = n == len(names)
		} else if patterns[p] == "**" {
			result = match(p+1, n) || (n < len(names) && match(p, n+1))
		} else if n < len(names) {
			ok, _ := path.Match(patterns[p], names[n])
			result = ok && match(p+1, n+1)
		}
		memo[key] = result
		return result
	}
	return match(0, 0)
}

func (w *ServerWorker) eligibleUploadSources(cfg *config.UploadConfig, now time.Time, next map[string]time.Time, draining map[string]bool) []string {
	sources := []string{}
	paused := w.getCfgSnapshot().Paused
	for _, mapping := range cfg.Mappings {
		if paused && mapping.AnalysisMode != "none" {
			continue
		}
		if mapping.StartSizeGiB == 0 {
			sources = append(sources, mapping.Source)
			continue
		}
		fingerprint := fmt.Sprintf("%s:%g:%d", mapping.Source, mapping.StartSizeGiB, mapping.CheckIntervalMinutes)
		if !now.Before(next[fingerprint]) {
			size, err := w.db.PendingUploadBytes(w.rec.ID, mapping.Source)
			if err == nil {
				if size == 0 {
					draining[fingerprint] = false
				} else if float64(size) >= mapping.StartSizeGiB*1024*1024*1024 {
					draining[fingerprint] = true
				}
			} else {
				draining[fingerprint] = false
			}
			next[fingerprint] = now.Add(time.Duration(max(1, mapping.CheckIntervalMinutes)) * time.Minute)
		}
		if draining[fingerprint] {
			sources = append(sources, mapping.Source)
		}
	}
	// Configuration edits cannot grow the scheduler caches without a bound.
	if len(next) > 128 {
		clear(next)
		clear(draining)
	}
	return sources
}

func cleanEmptyUploadDirectories(rootPath, relative string, minDepth int) {
	if minDepth <= 0 {
		return
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return
	}
	defer root.Close()
	for dir := filepath.Dir(relative); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
		if len(strings.Split(filepath.ToSlash(dir), "/")) < minDepth {
			return
		}
		info, err := root.Lstat(dir)
		if err != nil || !info.IsDir() || root.Remove(dir) != nil {
			return
		}
	}
}
