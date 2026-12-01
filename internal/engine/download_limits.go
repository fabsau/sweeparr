package engine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
	"github.com/fabsau/sweeparr/internal/upload"
)

func (w *ServerWorker) reconcileDownloadLimits() {
	clients := w.getCfgSnapshot().Uploads.DownloadClients
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	wasFailing := map[string]bool{}
	for {
		select {
		case <-w.stopCh:
			ctx, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 8*time.Second)
			for _, client := range clients {
				_ = w.reconcileClientLimit(ctx, client, "download", 0)
				if supportsTorrentUploadLimit(client.Kind) {
					_ = w.reconcileClientLimit(ctx, client, "upload", 0)
				}
			}
			cancel()
			return
		case <-ticker.C:
		}
		tier := w.activeStreamLimits(w.getCfgSnapshot().Uploads)
		if w.getCfgSnapshot().DryRun {
			tier = config.UploadRate{}
		}
		for _, client := range clients {
			ctx, cancel := context.WithTimeout(w.ctx, 8*time.Second)
			requested := tier.DownloadKiBps * 1024
			if client.Kind == "rdtclient" {
				requested = tier.RDTDownloadMiBps * 1024 * 1024
			}
			err := w.reconcileClientLimit(ctx, client, "download", requested)
			if supportsTorrentUploadLimit(client.Kind) {
				if e := w.reconcileClientLimit(ctx, client, "upload", tier.TorrentUploadKiBps*1024); err == nil {
					err = e
				}
			}
			cancel()
			if err != nil && !wasFailing[client.Name] {
				w.db.AddEvent(w.rec.ID, "warning", "upload", fmt.Sprintf("%s bandwidth management: %v", client.Name, err))
			}
			wasFailing[client.Name] = err != nil
		}
	}
}

func supportsTorrentUploadLimit(kind string) bool {
	return kind == "qbittorrent" || kind == "transmission" || kind == "deluge"
}

func (w *ServerWorker) reconcileClientLimit(ctx context.Context, client config.DownloadClient, direction string, requested int64) error {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(client.Kind+"\x00"+client.URL+"\x00"+direction)))
	lease, err := w.db.GetRateLease(w.rec.ID, key)
	if err != nil || (requested == 0 && lease == nil) {
		return err
	}
	current, err := upload.DownloadLimit(ctx, client, direction)
	if err != nil {
		return err
	}
	base := current
	if lease != nil && (current == lease.Applied || current == lease.Pending || current == lease.Baseline) {
		base = lease.Baseline
	}
	if requested == 0 {
		if current != base {
			if err := upload.SetDownloadLimit(ctx, client, direction, base); err != nil {
				return err
			}
		}
		return w.db.ClearRateLease(w.rec.ID, key)
	}
	if base > 0 {
		requested = min(base, requested)
	}
	if client.Kind == "transmission" {
		requested = max(1000, (requested/1000)*1000)
	}
	if lease != nil && lease.Baseline == base && current == requested && lease.Applied == requested && lease.Pending == requested {
		return nil
	}
	if lease == nil && current == requested {
		return nil
	}
	if err := w.db.SaveRateLease(w.rec.ID, key, base, current, requested); err != nil {
		return err
	}
	if current != requested {
		if err := upload.SetDownloadLimit(ctx, client, direction, requested); err != nil {
			return err
		}
	}
	return w.db.SaveRateLease(w.rec.ID, key, base, requested, requested)
}
