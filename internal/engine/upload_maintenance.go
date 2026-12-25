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
	added, err := w.db.QueueUploadMaintenance(w.rec.ID, *task, maintenanceFingerprint(task)+":"+strconv.FormatInt(time.Now().UnixNano(), 10))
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
		added, err := w.db.QueueUploadMaintenance(w.rec.ID, task, maintenanceFingerprint(&task)+":schedule:"+slot)
		if added && err == nil {
			_ = w.db.SetAppSetting(key, slot)
			w.bumpVersion(false)
		}
	}
}

func (w *ServerWorker) validateMaintenanceTask(cfg *config.UploadConfig, task *config.UploadMaintenance) error {
	currentSnap := w.getCfgSnapshot()
	if currentSnap.DryRun {
		return fmt.Errorf("%w: server dry-run enabled; halting live maintenance", errTransferIntervention)
	}
	currentCfg := currentSnap.Uploads
	if currentCfg == nil || !currentCfg.Enabled {
		return fmt.Errorf("%w: uploads integration disabled or removed; halting live maintenance", errTransferIntervention)
	}
	current := findMaintenance(currentCfg, task.Name)
	if current == nil || maintenanceFingerprint(current) != maintenanceFingerprint(task) {
		return fmt.Errorf("%w: maintenance task configuration changed or retired; queue the current task", errTransferIntervention)
	}
	if !task.DryRun && current.DryRun {
		return fmt.Errorf("%w: maintenance task switched to dry-run; halting live mutation", errTransferIntervention)
	}
	return nil
}

func (w *ServerWorker) performUploadMaintenance(ctx context.Context, cfg *config.UploadConfig, job db.UploadJob) error {
	task := job.Task
	if task == nil || task.Kind != job.Kind || !strings.HasPrefix(job.Identity, maintenanceFingerprint(task)+":") {
		return errSourceChanged
	}
	if err := w.validateMaintenanceTask(cfg, task); err != nil {
		return err
	}
	client, err := upload.NewClient(cfg)
	if err != nil {
		return err
	}
	if task.Kind == "whiteout" {
		if err := w.cleanWhiteoutFiles(ctx, client, cfg, *task); err != nil {
			return fmt.Errorf("%w: whiteout stopped with remaining markers retained: %w", errTransferIntervention, err)
		}
		return nil
	}
	rate := w.activeStreamLimits(cfg).UploadKiBps
	execution := job.Execution
	if execution == nil {
		execution = &db.UploadExecution{}
	}
	if execution.Next < 0 || execution.Next > len(execution.Files) || execution.Target < 0 || execution.Target > len(task.Targets) || (task.Kind == "move" && len(execution.Files) > task.MaxDeletes) {
		return fmt.Errorf("%w: saved maintenance checkpoint is invalid", errTransferIntervention)
	}
	if task.Kind == "move" {
		if !execution.Planned {
			files, err := client.MoveCandidates(ctx, *task)
			if err != nil {
				return err
			}
			eligible := files[:0]
			for _, file := range files {
				if task.AllowUnanalyzedMedia || !isPrimaryMediaFile(file.Path) {
					eligible = append(eligible, file)
				}
			}
			execution.Files, execution.Planned = eligible, true
			if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
				return err
			}
		}
		if execution.Next < len(execution.Files) {
			if len(cfg.StreamLimits) != 0 {
				if err := w.reconcileRcloneBandwidth(ctx, client, cfg, rate, false); err != nil {
					return err
				}
			}
		}
		for execution.Next < len(execution.Files) {
			file := execution.Files[execution.Next]
			if !task.AllowUnanalyzedMedia && isPrimaryMediaFile(file.Path) {
				return fmt.Errorf("%w: saved maintenance plan contains media; use a verified upload mapping", errTransferIntervention)
			}
			group := fmt.Sprintf("%s-mover-%x", w.uploadJobGroup(job), sha256.Sum256([]byte(file.Path)))
			err := w.runAccountMaintenance(ctx, client, cfg, job, execution, *task, 0, group, rate, func(target config.UploadRemote, remoteGroup string) (upload.Job, error) {
				if err := w.validateMaintenanceTask(cfg, task); err != nil {
					return upload.Job{}, err
				}
				unchanged, err := client.MoveSourceUnchanged(ctx, task.Source, file)
				if err != nil {
					return upload.Job{}, err
				}
				if !unchanged {
					return upload.Job{}, fmt.Errorf("%w: remote move source changed or disappeared; inspect the saved task before retrying", errTransferIntervention)
				}
				if err := w.validateMaintenanceTask(cfg, task); err != nil {
					return upload.Job{}, err
				}
				return client.MoveFile(ctx, *task, target, file.Path, remoteGroup)
			})
			if err != nil {
				return err
			}
			execution.Next++
			clearMaintenanceRemote(execution)
			if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
				return err
			}
		}
		return nil
	}
	if len(cfg.StreamLimits) != 0 {
		if err := w.reconcileRcloneBandwidth(ctx, client, cfg, rate, false); err != nil {
			return err
		}
	}
	for execution.Target < len(task.Targets) {
		group := fmt.Sprintf("%s-maintenance-%d", w.uploadJobGroup(job), execution.Target)
		if err := w.runAccountMaintenance(ctx, client, cfg, job, execution, *task, execution.Target, group, rate, func(target config.UploadRemote, remoteGroup string) (upload.Job, error) {
			if err := w.validateMaintenanceTask(cfg, task); err != nil {
				return upload.Job{}, err
			}
			return client.Replicate(ctx, *task, target, remoteGroup)
		}); err != nil {
			return err
		}
		execution.Target++
		clearMaintenanceRemote(execution)
		if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
			return err
		}
	}
	return nil
}

var errTransferIntervention = errors.New("transfer needs intervention")

func clearMaintenanceRemote(execution *db.UploadExecution) {
	execution.RemoteID = 0
	execution.ExecuteID = ""
	execution.Group = ""
	execution.Started = false
}

func (w *ServerWorker) runMaintenanceRemote(ctx context.Context, client *upload.Client, job db.UploadJob, execution *db.UploadExecution, group string, rate int64, mirror bool, start func() (upload.Job, error)) (result error) {
	remote := upload.Job{ID: execution.RemoteID, ExecuteID: execution.ExecuteID}
	if remote.ID != 0 {
		if execution.Group != group {
			return fmt.Errorf("%w: saved remote task does not match its checkpoint", errTransferIntervention)
		}
		status, err := client.Status(ctx, remote)
		if err != nil {
			if errors.Is(err, upload.ErrJobMissing) || errors.Is(err, upload.ErrInstanceChanged) {
				if mirror {
					return fmt.Errorf("%w: mirror outcome is unknown; inspect rclone before queuing another mirror", errTransferIntervention)
				}
				clearMaintenanceRemote(execution)
				if saveErr := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); saveErr != nil {
					return saveErr
				}
			}
			return err
		}
		if status.Finished && status.Success {
			return nil
		}
	} else {
		var err error
		remote, err = client.ExclusiveRunning(ctx, group, "sweeparr-"+w.rec.ID+"-")
		if err != nil {
			return err
		}
		if remote.ID == 0 {
			if mirror && execution.Started {
				return fmt.Errorf("%w: previous mirror may have run; inspect its result before queuing another mirror", errTransferIntervention)
			}
			execution.Group, execution.Started = group, true
			if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
				return err
			}
			remote, err = start()
			if err != nil {
				if mirror {
					return fmt.Errorf("%w: mirror submission outcome is unknown; inspect rclone before queuing another mirror", errTransferIntervention)
				}
				return err
			}
		}
		execution.RemoteID, execution.ExecuteID, execution.Group = remote.ID, remote.ExecuteID, group
		if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = client.StopGroup(stop, group) //nolint:contextcheck // detached timeout required to stop remote rclone job after cancellation
			return err
		}
	}
	finished := false
	defer func() { //nolint:contextcheck // cleanup uses detached timeout when parent context is canceled
		if !finished {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.StopGroup(stop, group); err != nil {
				w.db.AddEvent(w.rec.ID, "warning", "upload", "Remote maintenance cancellation is unconfirmed; retry will reconcile the saved remote task")
			}
		}
		if mirror && result != nil {
			result = fmt.Errorf("%w: mirror did not complete; inspect rclone before queuing another mirror: %w", errTransferIntervention, result)
		}
	}()
	status, err := w.waitUpload(ctx, client, remote, group, job.ID, rate, true)
	if err != nil {
		return err
	}
	finished = status.Finished
	if !status.Success {
		if !mirror {
			clearMaintenanceRemote(execution)
			if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
				return err
			}
		}
		if status.ImmutableConflict() {
			return errDestinationConflict
		}
		if failure := upload.ClassifyAccountFailure(status.Error); failure != nil {
			return failure
		}
		return errors.New("rclone maintenance job failed; inspect the configured rclone service log")
	}
	return nil
}

func (w *ServerWorker) cleanWhiteoutFiles(ctx context.Context, client *upload.Client, cfg *config.UploadConfig, task config.UploadMaintenance) error {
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
			count, err := client.DeleteWhiteout(ctx, target, filename, task.MaxDeletes-deleted, task.AllowTreeDeletes, func() error {
				return w.validateMaintenanceTask(cfg, &task)
			})
			deleted += count
			if err != nil {
				return err
			}
		}
		if err := w.validateMaintenanceTask(cfg, &task); err != nil {
			return err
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
