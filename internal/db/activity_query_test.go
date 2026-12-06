package db

import (
	"context"
	"fmt"
	"testing"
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
