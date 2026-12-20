package engine

import (
	"encoding/json"
	"errors"
	"time"
)

type savedArrTrigger struct {
	Trigger  PendingArrTrigger `json:"trigger"`
	Files    []string          `json:"files"`
	Attempts int               `json:"attempts"`
}

func (w *ServerWorker) arrPendingKey() string { return "arr_pending:" + w.rec.ID }

// Called with arrMu held. A webhook is acknowledged only after its complete
// batch is saved in SQLite, so debounce/refresh work survives service restarts.
func (w *ServerWorker) persistArrTriggersLocked() error {
	records := make([]savedArrTrigger, 0, len(w.arrTriggers))
	for _, trigger := range w.arrTriggers {
		files := make([]string, 0, len(trigger.files))
		for file := range trigger.files {
			files = append(files, file)
		}
		records = append(records, savedArrTrigger{Trigger: *trigger, Files: files, Attempts: trigger.attempts})
	}
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	if err := w.db.SetAppSetting(w.arrPendingKey(), string(data)); err != nil {
		return errors.New("could not persist pending Arr imports")
	}
	return nil
}

func (w *ServerWorker) restoreArrTriggers() {
	raw := w.db.GetAppSetting(w.arrPendingKey())
	if raw == "" {
		return
	}
	var records []savedArrTrigger
	if err := json.Unmarshal([]byte(raw), &records); err != nil || len(records) > 1024 {
		w.db.AddEvent(w.rec.ID, "error", "webhook", "Pending Arr import state could not be restored; check the database and resend the webhook")
		return
	}
	for _, record := range records {
		trigger := record.Trigger
		if trigger.ID == "" {
			continue
		}
		trigger.State = "debouncing"
		trigger.FiresAt = max(trigger.FiresAt, time.Now().Unix())
		trigger.attempts = record.Attempts
		trigger.files = map[string]struct{}{}
		for _, file := range record.Files {
			trigger.files[file] = struct{}{}
		}
		w.arrTriggers[trigger.ID] = &trigger
	}
}

func (w *ServerWorker) persistArrOrReportLocked() {
	if err := w.persistArrTriggersLocked(); err != nil {
		w.db.AddEvent(w.rec.ID, "error", "webhook", "Pending Arr import state could not be saved; an import may be replayed after restart")
	}
}
