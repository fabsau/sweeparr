package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestActivityCombinesOperationsBeforePagination(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().Unix()
	for i := range 160 {
		key := fmt.Sprint(i)
		_, err := d.sql.Exec(`INSERT INTO items(server_id,item_key,rating_key,library,kind,title,status,added_at) VALUES('srv1',?,?,'Movies','movie',?,'pending',?)`, key, key, fmt.Sprintf("Needle %03d", i*2), now)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.AddUpload("srv1", UploadJob{ItemKey: key, Title: fmt.Sprintf("Needle %03d", i*2+1), Library: "Movies", Path: key, Identity: key, Status: "queued"})
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := d.ActivityPage(ctx, "srv1", ActivityQuery{Search: "nEeDle", Sort: "title_asc", Page: 2, PageSize: 10})
	if err != nil || page.Total != 320 || len(page.Items) != 10 || page.Items[0].Title != "Needle 010" || page.Items[1].Operation != "upload" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	active, err := d.ActivityPage(ctx, "srv1", ActivityQuery{ActiveItem: "159"})
	if err != nil || active.Items[0].ItemKey != "159" || active.Items[0].Status != "active" {
		t.Fatal(active, err)
	}
	count := 0
	err = d.WalkActivity(ctx, "srv1", ActivityQuery{Search: "Needle"}, func(ActivityRow) error { count++; return nil })
	if err != nil || count != 320 {
		t.Fatalf("export: %d %v", count, err)
	}
	page, err = d.ActivityPage(ctx, "srv1", ActivityQuery{Libraries: []string{"TV Shows"}})
	if err != nil || page.Total != 0 {
		t.Fatalf("library scope: %+v %v", page, err)
	}
	page, err = d.ActivityPage(ctx, "other-server", ActivityQuery{})
	if err != nil || page.Total != 0 {
		t.Fatal("server boundary failed", err)
	}
	page, err = d.ActivityPage(ctx, "srv1", ActivityQuery{Operation: "upload", Status: "queued", Search: "%"})
	if err != nil || page.Total != 0 {
		t.Fatal("literal wildcard search", err)
	}
}

func TestActivityHistoryAndWaitingStates(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().Unix()
	d.AddScanHistory(HistoryRow{ServerID: "srv1", ItemKey: "gone", Title: "Analysis failure", Library: "Movies", Status: "exhausted", FinishedAt: now, AddedCaps: []string{"intro"}})
	for i, status := range []string{"waiting_scan", "uploaded", "failed"} {
		if _, err := d.AddUpload("srv1", UploadJob{Title: status, Library: "Movies", Path: status, Identity: status, Kind: "move", Status: status, FinishedAt: map[bool]int64{true: now}[i > 0]}); err != nil {
			t.Fatal(err)
		}
	}
	queue, err := d.ActivityPage(ctx, "srv1", ActivityQuery{})
	if err != nil || queue.Total != 1 || queue.Items[0].Status != "waiting" {
		t.Fatalf("queue=%+v %v", queue, err)
	}
	history, err := d.ActivityPage(ctx, "srv1", ActivityQuery{History: true, Status: "failed"})
	if err != nil || history.Total != 2 {
		t.Fatalf("history=%+v %v", history, err)
	}
	for _, row := range history.Items {
		if row.Operation == "analysis" && (row.CanRetry || len(row.Added) != 1) {
			t.Fatalf("unsafe retry or lost capabilities: %+v", row)
		}
	}
	history, err = d.ActivityPage(ctx, "srv1", ActivityQuery{History: true, Capability: "added:intro"})
	if err != nil || history.Total != 1 {
		t.Fatalf("capabilities=%+v %v", history, err)
	}
	counts, err := d.ActivityCounts("srv1")
	if err != nil || counts.History != 3 || counts.Queue != 1 {
		t.Fatal(counts, err)
	}
}

func TestAddedTimeFilterAffectsWholeCatalog(t *testing.T) {
	d := openTestDB(t)
	for i, added := range []int{100, 200} {
		_, err := d.sql.Exec(`INSERT INTO items(server_id,item_key,rating_key,library,kind,title,added_at) VALUES('srv1',?,?,'Movies','movie','test',?)`, fmt.Sprint(i), fmt.Sprint(i), added)
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := d.QueryItems(ItemQuery{ServerID: "srv1", AddedSince: 150})
	if err != nil || page.Total != 1 || page.Items[0].AddedAt != 200 {
		t.Fatal(page, err)
	}
}

func TestCatalogShowsOutstandingTransferBeforeCompletedPart(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.sql.Exec(`INSERT INTO items(server_id,item_key,rating_key,library,kind,title,status) VALUES('srv1','movie','1','Movies','movie','Movie','complete')`); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"failed", "uploaded"} {
		if _, err := d.AddUpload("srv1", UploadJob{ItemKey: "movie", Title: "Movie", Library: "Movies", Path: status, Identity: status, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := d.QueryItems(ItemQuery{ServerID: "srv1", Status: "transfer:failed"})
	if err != nil || page.Total != 1 || page.Items[0].Transfer.Status != "failed" || page.Items[0].Transfer.Total != 2 {
		t.Fatal(page, err)
	}
	page, err = d.QueryItems(ItemQuery{ServerID: "srv1", Status: "pending,transfer:failed"})
	if err != nil || page.Total != 1 {
		t.Fatal(page, err)
	}
}

func TestClearActivityPreservesPendingJobs(t *testing.T) {
	d := openTestDB(t)
	for _, status := range []string{"queued", "retry", "uploading", "uploaded", "failed"} {
		if _, err := d.AddUpload("srv1", UploadJob{Title: status, Path: status, Identity: status, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ClearActivityHistory("srv1"); err != nil {
		t.Fatal(err)
	}
	page, err := d.ActivityPage(context.Background(), "srv1", ActivityQuery{})
	if err != nil || page.Total != 3 {
		t.Fatal(page, err)
	}
	history, err := d.ActivityPage(context.Background(), "srv1", ActivityQuery{History: true})
	if err != nil || history.Total != 0 {
		t.Fatal(history, err)
	}
}

func TestActivityNormalizesNullCapabilities(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.sql.Exec(`INSERT INTO items(server_id,item_key,rating_key,library,kind,title,status,missing_json) VALUES('srv1','null','1','Movies','movie','Null capabilities','pending','null')`); err != nil {
		t.Fatal(err)
	}
	page, err := d.ActivityPage(context.Background(), "srv1", ActivityQuery{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Missing == nil || page.Items[0].Added == nil {
		t.Fatal(page, err)
	}
}
