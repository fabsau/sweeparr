package db

import (
	"context"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

func TestTransferLedgerReopenHistoryAndCatalogViews(t *testing.T) {
	d := openTestDB(t)
	var seq int
	var name, path string
	if err := d.sql.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	item := MediaItem{Key: "episode", RatingKey: "1", Title: "Episode", GrandparentTitle: "Series", ParentTitle: "Season 1", Library: "Series", Kind: "episode", Status: "complete"}
	if err := d.UpsertItems("srv1", []MediaItem{item}); err != nil {
		t.Fatal(err)
	}
	for _, job := range []UploadJob{{ItemKey: item.Key, Path: "/media/one", Identity: "one", Status: "uploaded", Bytes: 100, FinishedAt: time.Now().Unix()}, {ItemKey: item.Key, Path: "/media/two", Identity: "two", Status: "queued", Bytes: 200}, {ItemKey: item.Key, Path: "/media/three", Identity: "three", Status: "retry", Bytes: 300, NextAt: time.Now().Add(time.Hour).Unix()}} {
		if _, err := d.AddUpload("srv1", job); err != nil {
			t.Fatal(err)
		}
	}
	task := config.UploadMaintenance{Name: "copy", Kind: "replication", Source: config.UploadRemote{Remote: "original"}, Targets: []config.UploadRemote{{Remote: "backup"}}}
	if _, err := d.QueueUploadMaintenance("srv1", task, "slot"); err != nil {
		t.Fatal(err)
	}
	queued, _, err := d.UploadJobs("srv1", 1, 20, UploadFilters{Kind: "replication"})
	if err != nil || len(queued) != 1 {
		t.Fatal(queued, err)
	}
	if err := d.SaveUploadExecution("srv1", queued[0].ID, &UploadExecution{Planned: true, Next: 1, Files: []UploadMoveFile{{Path: "first"}}, RemoteID: 42, ExecuteID: "instance", Group: "checkpoint"}); err != nil {
		t.Fatal(err)
	}
	first, err := d.AcquireUpload("srv1")
	if err != nil || first.Path != "/media/two" {
		t.Fatal(first, err)
	}
	d.Close()
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.RecoverUploads("srv1"); err != nil {
		t.Fatal(err)
	}
	jobs, _, err := d.UploadJobs("srv1", 1, 20, UploadFilters{ItemKey: item.Key})
	if err != nil || len(jobs) != 3 {
		t.Fatal(jobs, err)
	}
	for _, job := range jobs {
		if job.ID == first.ID && (job.Status != "retry" || !job.CanRetry || job.Attempts != 1) {
			t.Fatalf("interrupted job did not recover: %+v", job)
		}
	}
	if err := d.ClearActivityHistory("srv1"); err != nil {
		t.Fatal(err)
	}
	d.PruneUploads("srv1", time.Now().Add(time.Hour).Unix())
	history, err := d.ActivityPage(context.Background(), "srv1", ActivityQuery{History: true})
	if err != nil || history.Total != 0 {
		t.Fatal(history, err)
	}
	page, err := d.QueryItems(ItemQuery{ServerID: "srv1", Status: "transfer:retry"})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	state := page.Items[0].Transfer
	if state == nil || state.Total != 3 || state.Completed != 1 || state.Retrying != 2 || state.Bytes != 600 || state.CompletedBytes != 100 || state.RetryAt == 0 {
		t.Fatalf("incomplete durable state: %+v", state)
	}
	groups, err := d.QueryGroups(ItemQuery{ServerID: "srv1"})
	if err != nil || len(groups.Groups) != 1 || groups.Groups[0].Transfer == nil || groups.Groups[0].Transfer.Total != 3 {
		t.Fatal(groups, err)
	}
	exported := 0
	if err := d.WalkItems(ItemQuery{ServerID: "srv1"}, func(item MediaItem) error {
		exported++
		if item.Transfer == nil || item.Transfer.Total != 3 {
			t.Error("export omitted file jobs")
		}
		return nil
	}); err != nil || exported != 1 {
		t.Fatal(exported, err)
	}
	if added, err := d.AddUpload("srv1", UploadJob{ItemKey: item.Key, Path: "/media/one", Identity: "one", Status: "queued"}); err != nil || added {
		t.Fatal("clearing history erased transfer receipt", err)
	}
	hidden, _, err := d.UploadJobs("srv1", 1, 20, UploadFilters{ItemKey: item.Key, IncludeHidden: true})
	if err != nil || len(hidden) != 3 {
		t.Fatal(hidden, err)
	}
	maintenance, _, err := d.UploadJobs("srv1", 1, 20, UploadFilters{Kind: "replication"})
	if err != nil || len(maintenance) != 1 || maintenance[0].Task == nil || maintenance[0].Task.Source.Remote != "original" {
		t.Fatal(maintenance, err)
	}
	if saved := maintenance[0].Execution; saved == nil || saved.Next != 1 || saved.RemoteID != 42 || saved.ExecuteID != "instance" {
		t.Fatalf("lost remote checkpoint after reopen: %+v", saved)
	}
}

func TestReplacementFileSupersedesOldFailureInEveryCatalogView(t *testing.T) {
	d := openTestDB(t)
	if err := d.UpsertItems("srv1", []MediaItem{{Key: "movie", Library: "Movies", Kind: "movie", Title: "Movie", Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	for _, job := range []UploadJob{{ItemKey: "movie", Path: "/media/movie", Identity: "old", Status: "failed"}, {ItemKey: "movie", Path: "/media/movie", Identity: "new", Status: "uploaded"}} {
		if _, err := d.AddUpload("srv1", job); err != nil {
			t.Fatal(err)
		}
	}
	failed, err := d.QueryItems(ItemQuery{ServerID: "srv1", Status: "transfer:failed"})
	if err != nil || failed.Total != 0 {
		t.Fatal("stale failure matched the current catalog", failed, err)
	}
	complete, err := d.QueryItems(ItemQuery{ServerID: "srv1", Status: "transfer:uploaded"})
	if err != nil || complete.Total != 1 || complete.Items[0].Transfer.Total != 1 {
		t.Fatal(complete, err)
	}
	jobs, total, err := d.UploadJobs("srv1", 1, 10, UploadFilters{ItemKey: "movie"})
	if err != nil || total != 2 || len(jobs) != 2 {
		t.Fatal("historical job was lost", jobs, err)
	}
}
