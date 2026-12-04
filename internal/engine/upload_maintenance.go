package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
	"golang.org/x/sys/unix"
)

func (w *ServerWorker) UploadMaintenanceNames() []string {
	cfg := w.getCfgSnapshot().Uploads
	names := []string{}
	if cfg != nil && cfg.Enabled {
		for _, task := range cfg.Maintenance {
			names = append(names, task.Name)
		}
	}
	return names
}

func (w *ServerWorker) QueueUploadMaintenance(name string) (bool, error) {
	cfg := w.getCfgSnapshot()
	task := findMaintenance(cfg.Uploads, name)
	if task == nil || cfg.DryRun {
		return false, nil
	}
	added, err := w.db.QueueUploadMaintenance(w.rec.ID, name, task.Kind, maintenanceFingerprint(task)+":"+strconv.FormatInt(time.Now().UnixNano(), 10))
	if err == nil && added {
		w.NotifyUploads()
		w.bumpVersion(false)
	}
	return added, err
}

func maintenanceFingerprint(task *config.UploadMaintenance) string {
	data, _ := json.Marshal(task)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func findMaintenance(cfg *config.UploadConfig, name string) *config.UploadMaintenance {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	for i := range cfg.Maintenance {
		if cfg.Maintenance[i].Name == name {
			return &cfg.Maintenance[i]
		}
	}
	return nil
}

func (w *ServerWorker) scheduleUploadMaintenance(cfg *config.UploadConfig, now time.Time) {
	if w.getCfgSnapshot().DryRun {
		return
	}
	for _, task := range cfg.Maintenance {
		if task.EveryMinutes <= 0 {
			continue
		}
		slot := strconv.FormatInt(now.Unix()/int64(task.EveryMinutes*60), 10)
		key := "upload_schedule:" + w.rec.ID + ":" + task.Name
		if w.db.GetAppSetting(key) == slot {
			continue
		}
		added, err := w.db.QueueUploadMaintenance(w.rec.ID, task.Name, task.Kind, maintenanceFingerprint(&task)+":schedule:"+slot)
		if added && err == nil {
			_ = w.db.SetAppSetting(key, slot)
			w.bumpVersion(false)
		}
	}
}

func (w *ServerWorker) performUploadMaintenance(ctx context.Context, cfg *config.UploadConfig, job db.UploadJob) error {
	task := findMaintenance(cfg, job.ItemKey)
	if task == nil || task.Kind != job.Kind || !strings.HasPrefix(job.Identity, maintenanceFingerprint(task)+":") || w.getCfgSnapshot().DryRun {
		return errSourceChanged
	}
	client, err := upload.NewClient(cfg)
	if err != nil {
		return err
	}
	if task.Kind == "whiteout" {
		return w.cleanWhiteoutFiles(ctx, client, *task)
	}
	rate := w.activeStreamLimits(cfg).UploadKiBps
	if len(cfg.StreamLimits) != 0 {
		if err := client.Rate(ctx, rate); err != nil {
			return err
		}
	}
	if task.Kind == "move" {
		files, err := client.MoveCandidates(ctx, *task)
		if err != nil {
			return err
		}
		for _, name := range files {
			group := fmt.Sprintf("sweeparr-%s-mover-%d-%x", w.rec.ID, job.ID, sha256.Sum256([]byte(name)))
			remote, err := client.Running(ctx, group)
			if err != nil {
				return err
			}
			if remote.ID == 0 {
				remote, err = client.MoveFile(ctx, *task, task.Targets[0], name, group)
			}
			if err != nil {
				return err
			}
			status, err := w.waitUpload(ctx, client, remote, group, job.ID, rate, true)
			if err != nil {
				return err
			}
			if !status.Success {
				return errors.New("remote mover failed; see the rclone service log")
			}
		}
		return nil
	}
	for index, target := range task.Targets {
		group := fmt.Sprintf("sweeparr-%s-maintenance-%d-%d", w.rec.ID, job.ID, index)
		remote, err := client.Running(ctx, group)
		if err != nil {
			return err
		}
		if remote.ID == 0 {
			remote, err = client.Replicate(ctx, *task, target, group)
			if err != nil {
				return err
			}
		}
		status, err := w.waitUpload(ctx, client, remote, group, job.ID, rate, true)
		if err != nil {
			return err
		}
		if !status.Success {
			return errors.New("rclone replication failed; see the rclone service log")
		}
	}
	return nil
}

func (w *ServerWorker) cleanWhiteoutFiles(ctx context.Context, client *upload.Client, task config.UploadMaintenance) error {
	root, err := os.OpenRoot(task.MarkerDir)
	if err != nil {
		return errors.New("whiteout directory is unavailable")
	}
	defer root.Close()
	const suffix = "_HIDDEN~"
	var visited, processed, deleted int
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		visited++
		if visited > 10000 || processed >= task.MaxDeletes {
			return fs.SkipAll
		}
		if entry.IsDir() || entry.Type() != 0 || !strings.HasSuffix(name, suffix) {
			return nil
		}
		filename := strings.TrimSuffix(name, suffix)
		if !filepath.IsLocal(filename) || filename == "." || strings.ContainsAny(filename, `:\`) || config.HasControlChars(filename) {
			return nil
		}
		marker, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer marker.Close()
		info, err := marker.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() != 0 || time.Since(info.ModTime()) < time.Minute {
			return nil
		}
		if err := unix.Flock(int(marker.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return nil
		}
		processed++
		if task.DryRun {
			return nil
		}
		for _, target := range task.Targets {
			count, err := client.DeleteWhiteout(ctx, target, filename, task.MaxDeletes-deleted, task.AllowTreeDeletes)
			deleted += count
			if err != nil {
				return err
			}
		}
		if current, err := root.Lstat(name); err == nil && os.SameFile(info, current) {
			return root.Remove(name)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("whiteout cleanup stopped; remaining markers were kept: %w", err)
	}
	w.db.AddEvent(w.rec.ID, "info", "upload", fmt.Sprintf("Whiteout job %s checked %d eligible file marker(s)", task.Name, processed))
	return nil
}
