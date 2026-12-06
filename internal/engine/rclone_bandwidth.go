package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/upload"
)

type rcloneBandwidthLease struct {
	Baseline upload.Bandwidth `json:"baseline"`
	Applied  upload.Bandwidth `json:"applied"`
	Pending  upload.Bandwidth `json:"pending"`
}

func (w *ServerWorker) rcloneBandwidthKey(cfg *config.UploadConfig) string {
	return fmt.Sprintf("rclone_bandwidth:%s:%x", w.rec.ID, sha256.Sum256([]byte(cfg.RcloneURL)))
}

func (w *ServerWorker) reconcileRcloneBandwidth(ctx context.Context, client *upload.Client, cfg *config.UploadConfig, requested int64, restore bool) error {
	key := w.rcloneBandwidthKey(cfg)
	raw := w.db.GetAppSetting(key)
	var lease *rcloneBandwidthLease
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &lease); err != nil {
			return fmt.Errorf("saved rclone bandwidth state is invalid")
		}
	}
	if restore && lease == nil {
		return nil
	}
	current, err := client.Bandwidth(ctx)
	if err != nil {
		return err
	}
	baseline := current
	if lease != nil && (current.Tx == lease.Applied.Tx || current.Tx == lease.Pending.Tx || current.Tx == lease.Baseline.Tx) {
		baseline.Tx = lease.Baseline.Tx
	}
	desired := baseline
	if !restore && requested > 0 {
		desired.Tx = requested * 1024
		if baseline.Tx > 0 {
			desired.Tx = min(desired.Tx, baseline.Tx)
		}
	}
	if restore {
		if current != desired {
			if err := client.SetBandwidth(ctx, desired); err != nil {
				return err
			}
		}
		return w.db.SetAppSetting(key, "")
	}
	if lease == nil && current == desired {
		return nil
	}
	save := func(applied upload.Bandwidth) error {
		data, err := json.Marshal(rcloneBandwidthLease{Baseline: baseline, Applied: applied, Pending: desired})
		if err != nil {
			return err
		}
		return w.db.SetAppSetting(key, string(data))
	}
	if err := save(current); err != nil {
		return err
	}
	if current != desired {
		if err := client.SetBandwidth(ctx, desired); err != nil {
			return err
		}
	}
	return save(desired)
}

func (w *ServerWorker) restoreRcloneBandwidth(ctx context.Context, cfg *config.UploadConfig) error {
	if w.db.GetAppSetting(w.rcloneBandwidthKey(cfg)) == "" {
		return nil
	}
	client, err := upload.NewClient(cfg)
	if err != nil {
		return err
	}
	return w.reconcileRcloneBandwidth(ctx, client, cfg, 0, true)
}
