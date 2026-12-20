package config

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type UploadMaintenance struct {
	RcloneOptions        RcloneOptions  `yaml:"rclone_options" json:"rclone_options"`
	Exclude              []string       `yaml:"exclude" json:"exclude"`
	Name                 string         `yaml:"name" json:"name"`
	Kind                 string         `yaml:"kind" json:"kind"`
	Source               UploadRemote   `yaml:"source" json:"source"`
	Targets              []UploadRemote `yaml:"targets" json:"targets"`
	MarkerDir            string         `yaml:"marker_dir" json:"marker_dir"`
	EveryMinutes         int            `yaml:"every_minutes" json:"every_minutes"`
	MaxDeletes           int            `yaml:"max_deletes" json:"max_deletes"`
	Mirror               bool           `yaml:"mirror" json:"mirror"`
	DryRun               bool           `yaml:"dry_run" json:"dry_run"`
	AllowUnanalyzedMedia bool           `json:"allow_unanalyzed_media"`
	AllowTreeDeletes     bool           `yaml:"allow_tree_deletes" json:"allow_tree_deletes"`
}

type UploadRemote struct {
	Accounts []string `yaml:"service_accounts,omitempty" json:"service_accounts,omitempty"`
	Remote   string   `yaml:"remote" json:"remote"`
	Prefix   string   `yaml:"prefix" json:"prefix"`
}

func (r UploadRemote) String() string { return r.Remote + ":" + r.Prefix }

func (r *UploadRemote) validate() bool {
	if !uploadRemoteName.MatchString(r.Remote) || !filepath.IsLocal(r.Prefix) || r.Prefix == "." ||
		HasControlChars(r.Prefix) || strings.ContainsAny(r.Prefix, `:\`) {
		return false
	}
	if validateAccountAliases(r.Remote, r.Accounts) != nil {
		return false
	}
	r.Prefix = path.Clean(r.Prefix)
	return r.Prefix != "."
}

func validateAccountAliases(primary string, aliases []string) error {
	if len(aliases) > 32 {
		return fmt.Errorf("at most 32 service account aliases are supported")
	}
	seen := map[string]bool{primary: true}
	for _, alias := range aliases {
		if !uploadRemoteName.MatchString(alias) || seen[alias] {
			return fmt.Errorf("service account aliases must be valid, unique and distinct from the primary remote")
		}
		seen[alias] = true
	}
	return nil
}

func (c *UploadConfig) validateMaintenance() error {
	if len(c.Maintenance) > 16 {
		return fmt.Errorf("uploads.maintenance supports up to 16 jobs")
	}
	names := map[string]bool{}
	for i := range c.Maintenance {
		job := &c.Maintenance[i]
		if err := ValidateRcloneOptions(job.RcloneOptions); err != nil {
			return err
		}
		if len(job.Exclude) > 32 {
			return fmt.Errorf("too many sync exclusions")
		}
		for _, pattern := range job.Exclude {
			if _, err := path.Match(pattern, ""); err != nil || len(pattern) > 256 || HasControlChars(pattern) {
				return fmt.Errorf("invalid sync exclusion")
			}
		}
		if !uploadRemoteName.MatchString(job.Name) || names[job.Name] || job.EveryMinutes < 0 || job.EveryMinutes > 43200 ||
			(job.EveryMinutes > 0 && job.EveryMinutes < 15) {
			return fmt.Errorf("uploads.maintenance[%d]: invalid name or interval", i)
		}
		names[job.Name] = true
		if len(job.Targets) < 1 || len(job.Targets) > 8 {
			return fmt.Errorf("uploads.maintenance[%d]: define between 1 and 8 remote targets", i)
		}
		targets := map[string]bool{}
		for j := range job.Targets {
			target := &job.Targets[j]
			if !target.validate() || targets[target.String()] {
				return fmt.Errorf("uploads.maintenance[%d]: invalid or duplicate remote target", i)
			}
			targets[target.String()] = true
		}
		if job.AllowUnanalyzedMedia && job.Kind != "move" {
			return fmt.Errorf("allow_unanalyzed_media applies only to moves")
		}
		switch job.Kind {
		case "replication", "move":
			if !job.Source.validate() || len(job.Source.Accounts) != 0 || job.MarkerDir != "" || job.AllowTreeDeletes {
				return fmt.Errorf("uploads.maintenance[%d]: replication requires a scoped source remote", i)
			}
			if job.Kind == "move" && (len(job.Targets) != 1 || job.Mirror) {
				return fmt.Errorf("remote moves require exactly one destination and cannot mirror")
			}
			for _, target := range job.Targets {
				for _, remote := range append(append([]string{}, target.Accounts...), target.Remote) {
					if job.AllowUnanalyzedMedia {
						for _, mapping := range c.Mappings {
							dest := strings.TrimRight(mapping.Destination, "/")
							sameRemote := mapping.Remote == remote || slices.Contains(mapping.Accounts, remote)
							overlaps := dest == "" || target.Prefix == dest || strings.HasPrefix(target.Prefix, dest+"/") || strings.HasPrefix(dest, target.Prefix+"/")
							if mapping.AnalysisMode != "none" && sameRemote && overlaps {
								return fmt.Errorf("unverified move %q overlaps an analysis-required upload destination", job.Name)
							}
						}
					}
					if remote == job.Source.Remote &&
						(target.Prefix == job.Source.Prefix || strings.HasPrefix(job.Source.Prefix, target.Prefix+"/") || strings.HasPrefix(target.Prefix, job.Source.Prefix+"/")) {
						return fmt.Errorf("uploads.maintenance[%d]: source and destination overlap", i)
					}
				}
			}
		case "whiteout":
			dir, err := lockedUploadDirectory(job.MarkerDir)
			if err != nil || job.Mirror {
				return fmt.Errorf("uploads.maintenance[%d]: whiteout cleanup requires a marker directory", i)
			}
			job.MarkerDir = dir
			for _, target := range job.Targets {
				if len(target.Accounts) > 0 {
					return fmt.Errorf("whiteout deletion targets do not support service-account rotation")
				}
			}
		default:
			return fmt.Errorf("uploads.maintenance[%d]: unsupported maintenance kind", i)
		}
		if job.Mirror || job.Kind == "whiteout" || job.Kind == "move" {
			if job.MaxDeletes < 1 || job.MaxDeletes > 1000 {
				return fmt.Errorf("uploads.maintenance[%d]: destructive operations require a deletion limit between 1 and 1000", i)
			}
		}
	}
	for _, mapping := range c.Mappings {
		if mapping.AfterUploadTask != "" && !names[mapping.AfterUploadTask] {
			return fmt.Errorf("upload mapping refers to an unknown after-upload task")
		}
	}
	return nil
}

type UploadHours struct {
	From  int `yaml:"from_hour" json:"from_hour"`
	Until int `yaml:"until_hour" json:"until_hour"`
}
