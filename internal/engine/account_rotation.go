package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/db"
	"github.com/fabsau/sweeparr/internal/upload"
)

type accountPool struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Remotes []string `json:"remotes"`
}

type AccountPoolStatus struct {
	ID           string               `json:"id"`
	Label        string               `json:"label"`
	Active       string               `json:"active"`
	BlockedUntil int64                `json:"blocked_until"`
	Reason       string               `json:"reason"`
	Accounts     []db.TransferAccount `json:"accounts"`
}

func accountServiceKey(cfg *config.UploadConfig) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.RcloneURL)))
}

func makeAccountPool(label, scope, primary string, aliases []string) accountPool {
	remotes := append(append([]string{}, aliases...), primary)
	payload, _ := json.Marshal(struct {
		Scope   string
		Remotes []string
	}{scope, remotes})
	return accountPool{ID: fmt.Sprintf("%x", sha256.Sum256(payload)), Label: label, Remotes: remotes}
}

func mappingAccountPool(mapping config.UploadMapping) accountPool {
	return makeAccountPool(mapping.Source, "upload:"+mapping.Source+":"+mapping.Destination, mapping.Remote, mapping.Accounts)
}

func taskAccountPool(task config.UploadMaintenance, index int) accountPool {
	target := task.Targets[index]
	return makeAccountPool(task.Name+" · "+target.Remote+":"+target.Prefix, fmt.Sprintf("task:%s:%d:%s", task.Name, index, target.Prefix), target.Remote, target.Accounts)
}

func configuredAccountPools(cfg *config.UploadConfig) []accountPool {
	pools := []accountPool{}
	if cfg == nil || !cfg.Enabled {
		return pools
	}
	for _, mapping := range cfg.Mappings {
		pools = append(pools, mappingAccountPool(mapping))
	}
	for _, task := range cfg.Maintenance {
		if task.Kind == "whiteout" {
			continue
		}
		for index := range task.Targets {
			pools = append(pools, taskAccountPool(task, index))
		}
	}
	return pools
}

func (w *ServerWorker) selectTransferAccount(cfg *config.UploadConfig, pool accountPool, now time.Time) (string, error) {
	service := accountServiceKey(cfg)
	state, err := w.db.TransferPoolState(w.rec.ID, service, pool.ID)
	if err != nil {
		return "", err
	}
	if state.BlockedUntil > now.Unix() {
		return "", rateQuotaWait{until: time.Unix(state.BlockedUntil, 0), reason: state.Reason, pool: pool.ID}
	}
	states, err := w.db.TransferAccountStates(w.rec.ID, service, pool.Remotes)
	if err != nil {
		return "", err
	}
	order := append([]string{}, pool.Remotes...)
	if index := slices.Index(order, state.Active); index >= 0 {
		order = append(order[index:], order[:index]...)
	}
	var earliest int64
	for _, remote := range order {
		blocked := states[remote].BlockedUntil
		if blocked <= now.Unix() {
			return remote, nil
		}
		if earliest == 0 || blocked < earliest {
			earliest = blocked
		}
	}
	if earliest == 0 {
		return "", errors.New("no configured rclone account is available")
	}
	return "", rateQuotaWait{until: time.Unix(earliest, 0), reason: "all_accounts_blocked", pool: pool.ID}
}

func (w *ServerWorker) rememberTransferAccount(cfg *config.UploadConfig, pool accountPool, remote string, job db.UploadJob, execution *db.UploadExecution) error {
	execution.Account = remote
	if err := w.db.SaveUploadExecution(w.rec.ID, job.ID, execution); err != nil {
		return errors.New("could not persist selected rclone account")
	}
	if err := w.db.SelectTransferAccount(w.rec.ID, accountServiceKey(cfg), pool.ID, remote); err != nil {
		return errors.New("could not persist rclone account selection")
	}
	w.mu.Lock()
	w.accountVersion++
	if w.uploadActive != nil && w.uploadActive.ID == job.ID {
		next := *w.uploadActive
		next.Account = remote
		w.uploadActive = &next
	}
	w.mu.Unlock()
	w.bumpVersion(true)
	return nil
}

func accountCooldown(cfg *config.UploadConfig, failure *upload.AccountFailure, now time.Time) time.Time {
	switch failure.Reason {
	case "request_limit", "account_rate_limit":
		return now.Add(time.Duration(accountDefault(cfg.RequestCooldownSeconds, 60)) * time.Second)
	case "authentication":
		return now.Add(time.Duration(accountDefault(cfg.AccountErrorCooldownMinutes, 60)) * time.Minute)
	default:
		return now.Add(time.Duration(accountDefault(cfg.QuotaCooldownMinutes, 1440)) * time.Minute)
	}
}

func (w *ServerWorker) blockTransferAccount(cfg *config.UploadConfig, pool accountPool, remote string, failure *upload.AccountFailure, until time.Time) error {
	var err error
	if failure.Scope == "account" {
		err = w.db.BlockTransferAccount(w.rec.ID, accountServiceKey(cfg), remote, failure.Reason, until.Unix())
	} else {
		err = w.db.HoldTransferPool(w.rec.ID, accountServiceKey(cfg), pool.ID, failure.Reason, until.Unix())
	}
	if err != nil {
		return errors.New("could not persist rclone account cooldown; rotation was stopped")
	}
	w.db.AddEvent(w.rec.ID, "warning", "upload", fmt.Sprintf("rclone %s: %s until %s", remote, failure.Reason, until.UTC().Format(time.RFC3339)))
	w.mu.Lock()
	w.accountVersion++
	w.mu.Unlock()
	w.bumpVersion(false)
	return nil
}

func (w *ServerWorker) TransferAccountPools() ([]AccountPoolStatus, error) {
	cfg := w.getCfgSnapshot().Uploads
	result := []AccountPoolStatus{}
	for _, pool := range configuredAccountPools(cfg) {
		state, err := w.db.TransferPoolState(w.rec.ID, accountServiceKey(cfg), pool.ID)
		if err != nil {
			return nil, err
		}
		states, err := w.db.TransferAccountStates(w.rec.ID, accountServiceKey(cfg), pool.Remotes)
		if err != nil {
			return nil, err
		}
		accounts := make([]db.TransferAccount, 0, len(pool.Remotes))
		for _, remote := range pool.Remotes {
			accounts = append(accounts, states[remote])
		}
		if state.BlockedUntil <= time.Now().Unix() {
			state.BlockedUntil = 0
			state.Reason = ""
			ready := false
			var earliest int64
			for _, account := range accounts {
				if account.BlockedUntil <= time.Now().Unix() {
					ready = true
					break
				}
				if earliest == 0 || account.BlockedUntil < earliest {
					earliest = account.BlockedUntil
				}
			}
			if !ready {
				state.BlockedUntil = earliest
				state.Reason = "all_accounts_blocked"
			}
		}
		result = append(result, AccountPoolStatus{ID: pool.ID, Label: pool.Label, Active: state.Active, BlockedUntil: state.BlockedUntil, Reason: state.Reason, Accounts: accounts})
	}
	return result, nil
}

func (w *ServerWorker) ResetTransferAccount(poolID, remote string) error {
	cfg := w.getCfgSnapshot().Uploads
	for _, pool := range configuredAccountPools(cfg) {
		if pool.ID == poolID && (remote == "" || slices.Contains(pool.Remotes, remote)) {
			pools := []string{pool.ID}
			if remote != "" {
				pools = nil
				for _, candidate := range configuredAccountPools(cfg) {
					if slices.Contains(candidate.Remotes, remote) {
						pools = append(pools, candidate.ID)
					}
				}
			}
			if err := w.db.ResetTransferCooldown(w.rec.ID, accountServiceKey(cfg), pool.ID, remote, pools); err != nil {
				return err
			}
			w.NotifyUploads()
			w.mu.Lock()
			w.accountVersion++
			w.mu.Unlock()
			w.bumpVersion(false)
			return nil
		}
	}
	return errors.New("configured rclone account pool was not found")
}

func accountDefault(value, fallback int) int {
	if value <= 0 {
		return fallback
	}
	return value
}

func (w *ServerWorker) runAccountMaintenance(ctx context.Context, client *upload.Client, cfg *config.UploadConfig, job db.UploadJob, execution *db.UploadExecution, task config.UploadMaintenance, index int, baseGroup string, rate int64, start func(config.UploadRemote, string) (upload.Job, error)) error {
	pool := taskAccountPool(task, index)
	for rotation := 0; rotation <= len(pool.Remotes); rotation++ {
		remote, group := execution.Account, execution.Group
		if !execution.Started {
			var err error
			remote, err = w.selectTransferAccount(cfg, pool, time.Now())
			if err != nil {
				return err
			}
			group = baseGroup + "-" + rand.Text()
			execution.Group = group
		}
		if remote == "" {
			return errors.New("saved maintenance account is unavailable")
		}
		if err := w.rememberTransferAccount(cfg, pool, remote, job, execution); err != nil {
			return err
		}
		target := task.Targets[index]
		target.Remote = remote
		target.Accounts = nil
		err := w.runMaintenanceRemote(ctx, client, job, execution, group, rate, task.Mirror, func() (upload.Job, error) { return start(target, group) })
		if err == nil {
			return nil
		}
		var failure *upload.AccountFailure
		if !errors.As(err, &failure) {
			return err
		}
		// Directory-copy errors can originate from either side. An authentication
		// error cannot safely identify which target credential failed.
		if failure.Reason == "authentication" {
			failure = &upload.AccountFailure{Reason: failure.Reason, Scope: "pool"}
		}
		until := accountCooldown(cfg, failure, time.Now())
		if saveErr := w.blockTransferAccount(cfg, pool, remote, failure, until); saveErr != nil {
			return saveErr
		}
		if task.Mirror {
			return err
		}
		if failure.Scope != "account" {
			return rateQuotaWait{until: until, reason: failure.Reason, pool: pool.ID}
		}
	}
	return errors.New("rclone maintenance account rotation exceeded the configured pool")
}

func (w *ServerWorker) seedDemoAccountPools() {
	if !w.demoMode || w.db.GetAppSetting("demo_account_pools:"+w.rec.ID) != "" {
		return
	}
	cfg := w.getCfgSnapshot().Uploads
	if cfg == nil || len(cfg.Mappings) == 0 {
		return
	}
	pool := mappingAccountPool(cfg.Mappings[0])
	if len(pool.Remotes) > 1 {
		_ = w.db.BlockTransferAccount(w.rec.ID, accountServiceKey(cfg), pool.Remotes[0], "upload_quota", time.Now().Add(45*time.Minute).Unix())
		_ = w.db.SelectTransferAccount(w.rec.ID, accountServiceKey(cfg), pool.ID, pool.Remotes[len(pool.Remotes)-1])
	}
	_ = w.db.SetAppSetting("demo_account_pools:"+w.rec.ID, "true")
	w.mu.Lock()
	w.accountVersion++
	w.mu.Unlock()
}
