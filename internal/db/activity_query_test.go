package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/fabsau/sweeparr/internal/config"
)

func TestTransferSearchFiltersBeforePagination(t *testing.T) {
	database := openTestDB(t)
	for i := range 600 {
		title := fmt.Sprintf("Item %03d", i)
		library := "Movies"
		path := fmt.Sprintf("/media/file-%d", i)
		if i%2 == 0 {
			title = "Needle " + title
		}
		if _, err := database.AddUpload("srv1", UploadJob{ItemKey: fmt.Sprint(i), Title: title, Library: library, Path: path, Identity: fmt.Sprint(i), Status: "queued"}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, total, err := database.UploadJobs("srv1", 2, 10, UploadFilters{Search: "nEeDlE", Sort: "title_asc"})
	if err != nil || total != 300 || len(jobs) != 10 || jobs[0].Title != "Needle Item 020" {
		t.Fatalf("search/page: %d %v %v", total, jobs, err)
	}
	jobs, total, err = database.UploadJobs("srv1", 1, 10, UploadFilters{Search: "file-599"})
	if err != nil || total != 1 || jobs[0].Title != "Item 599" {
		t.Fatalf("path search: %v %v", jobs, err)
	}
	_, total, err = database.UploadJobs("srv1", 1, 10, UploadFilters{Search: "%"})
	if err != nil || total != 0 {
		t.Fatal("search treated literal percent as a wildcard")
	}
}

func TestTransferExportHasNoPageLimit(t *testing.T) {
	database := openTestDB(t)
	for i := range 300 {
		if _, err := database.AddUpload("srv1", UploadJob{Title: fmt.Sprint(i), Path: fmt.Sprint(i), Identity: "same", Status: "queued"}); err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	if err := database.WalkUploads(context.Background(), "srv1", UploadFilters{}, func(UploadJob) error { count++; return nil }); err != nil {
		t.Fatal(err)
	}
	if count != 300 {
		t.Fatalf("export truncated to %d", count)
	}
}

func TestActivityQueueStaysFastDuringLargeCatalogSyncAndResetPreservesPublished(t *testing.T) {
	d, err := Open(t.TempDir() + "/stress.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	srv := ServerRecord{ID: "srv1", Name: "FLIX", Kind: "plex", URL: "http://plex:32400", Enabled: true, Config: config.DefaultScannerConfig()}
	if err := d.UpsertServer(srv); err != nil {
		t.Fatal(err)
	}
	for batch := 0; batch < 30; batch++ {
		items := make([]MediaItem, 0, 100)
		for i := 0; i < 100; i++ {
			idx := batch*100 + i
			items = append(items, MediaItem{
				Key: fmt.Sprintf("Series:%d", idx), RatingKey: fmt.Sprintf("%d", idx), Library: "Series", Kind: "episode",
				Title: fmt.Sprintf("Episode %d", idx), GrandparentTitle: "Show", Status: "pending",
				Missing: []string{"previews"}, AddedAt: int64(1700000000 + idx),
			})
		}
		if err := d.UpsertItems("srv1", items); err != nil {
			t.Fatal(err)
		}
	}

	// Global ResetRetries(srv1, nil) must preserve published previews on unrelated pending zero-attempt items.
	if err := d.SaveAnalysisProgress("srv1", "Series:101", AnalysisProgress{
		Version: "v1",
		Caps: map[string]CapabilityAttempt{
			"previews": {Attempts: 3, PublishedAt: 123, PublishedJobID: "pub-1", AnalyzeAttemptedAt: 456},
		},
	}); err != nil {
		t.Fatal(err)
	}
	n, err := d.ResetRetries("srv1", nil)
	if err != nil || n != 0 {
		t.Fatalf("expected 0 resets, got n=%d err=%v", n, err)
	}
	gotProg, err := d.AnalysisProgress("srv1", "Series:101", "v1")
	if err != nil || gotProg.Caps["previews"].PublishedAt != 123 || gotProg.Caps["previews"].PublishedJobID != "pub-1" || gotProg.Caps["previews"].AnalyzeAttemptedAt != 456 {
		t.Fatalf("global ResetRetries wiped unrelated published progress: %+v err=%v", gotProg, err)
	}

	// Targeted ResetRetries must also preserve published preview checkpoints while clearing non-published attempts.
	if err := d.SaveAnalysisProgress("srv1", "Series:101", AnalysisProgress{
		Version: "v1",
		Caps: map[string]CapabilityAttempt{
			"previews": {Attempts: 3, PublishedAt: 123, PublishedJobID: "pub-1", AnalyzeAttemptedAt: 456},
			"credits":  {Attempts: 2, Error: "failed"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ResetRetries("srv1", []string{"Series:101"}); err != nil {
		t.Fatal(err)
	}
	gotProg, err = d.AnalysisProgress("srv1", "Series:101", "v1")
	if err != nil || gotProg.Caps["previews"].PublishedAt != 123 || gotProg.Caps["credits"].Attempts != 0 {
		t.Fatalf("targeted ResetRetries must preserve published previews and clear non-published credits: %+v err=%v", gotProg, err)
	}

	// Due durable published item (Series:101, even with empty/overwritten display text)
	// should be prioritized fairly ahead of older unstarted scans.
	_ = d.MarkItemResult("srv1", "Series:101", "pending", 0, time.Now().Unix()-1, "Plex already processing media", []string{"previews"})
	cfg := config.DefaultScannerConfig()
	cfg.EnabledLibraries = []string{"Series"}
	next, err := d.PickNextItem("srv1", cfg)
	if err != nil || next == nil || next.Key != "Series:101" {
		t.Fatalf("expected durable published item Series:101 to be prioritized fairly, got %+v err=%v", next, err)
	}

	// Concurrent catalog sync writes + queue paging + app_settings reads must succeed with zero errors and bounded latency.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for b := 0; b < 5; b++ {
			items := make([]MediaItem, 0, 100)
			for i := 0; i < 100; i++ {
				idx := b*100 + i
				items = append(items, MediaItem{
					Key: fmt.Sprintf("Series:%d", idx), RatingKey: fmt.Sprintf("%d", idx), Library: "Series", Kind: "episode",
					Title: fmt.Sprintf("Episode %d", idx), GrandparentTitle: "Show", Status: "pending",
					Missing: []string{"previews"}, AddedAt: int64(1700000000 + idx),
				})
			}
			_ = d.UpsertItems("srv1", items)
		}
	}()
	start := time.Now()
	for i := 0; i < 10; i++ {
		pg, err := d.ActivityPage(t.Context(), "srv1", ActivityQuery{Page: 1, PageSize: 50})
		if err != nil || pg.Total != 3000 || len(pg.Items) != 50 {
			t.Fatalf("ActivityPage failed during sync: total=%d len=%d err=%v", pg.Total, len(pg.Items), err)
		}
		_ = d.GetAppSetting("external_proxy_auth_origins")
	}
	<-done
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("10 ActivityPage queries during sync took too long: %s", elapsed)
	}
}
