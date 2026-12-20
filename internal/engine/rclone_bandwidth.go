package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/upload"
)

type rcloneBandwidthLease struct {
	Baseline upload.Bandwidth `json:"baseline"`
	Applied  upload.Bandwidth `json:"applied"`
	Pending  upload.Bandwidth `json:"pending"`
}

func (w *ServerWorker) rcloneBandwidthKey(cfg *config.UploadConfig) string {
	return fmt.Sprintf("rclone_bandwidth:%x", sha256.Sum256([]byte(strings.TrimRight(cfg.RcloneURL, "/"))))
}

// A daemon has one bandwidth setting even when several servers use it.
// Only serialize the short RC read/modify/write sequence for that daemon.
type bandwidthGroup struct {
	gate   chan struct{}
	refs   int
	limits map[string]int64
}

var bandwidthGroups = struct {
	sync.Mutex
	byKey map[string]*bandwidthGroup
}{byKey: make(map[string]*bandwidthGroup)}

func (w *ServerWorker) reconcileRcloneBandwidth(ctx context.Context, client *upload.Client, cfg *config.UploadConfig, requested int64, restore bool) error {
	key := w.rcloneBandwidthKey(cfg)
	groupKey := fmt.Sprintf("%p:%s", w.db, key)
	bandwidthGroups.Lock()
	group := bandwidthGroups.byKey[groupKey]
	if group == nil {
		group = &bandwidthGroup{gate: make(chan struct{}, 1), limits: make(map[string]int64)}
		bandwidthGroups.byKey[groupKey] = group
	}
	group.refs++
	bandwidthGroups.Unlock()
	defer func() {
		bandwidthGroups.Lock()
		group.refs--
		if group.refs == 0 && len(group.limits) == 0 {
			delete(bandwidthGroups.byKey, groupKey)
		}
		bandwidthGroups.Unlock()
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case group.gate <- struct{}{}:
		defer func() { <-group.gate }()
	}
	if restore {
		delete(group.limits, w.rec.ID)
	} else {
		group.limits[w.rec.ID] = requested
	}
	requested = 0
	for _, limit := range group.limits {
		if limit > 0 && (requested == 0 || limit < requested) {
			requested = limit
		}
	}
	restore = len(group.limits) == 0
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
	if cfg == nil {
		return nil
	}
	bandwidthGroups.Lock()
	active := bandwidthGroups.byKey[fmt.Sprintf("%p:%s", w.db, w.rcloneBandwidthKey(cfg))] != nil
	bandwidthGroups.Unlock()
	if !active && w.db.GetAppSetting(w.rcloneBandwidthKey(cfg)) == "" {
		return nil
	}
	client, err := upload.NewClient(cfg)
	if err != nil {
		return err
	}
	return w.reconcileRcloneBandwidth(ctx, client, cfg, 0, true)
}
