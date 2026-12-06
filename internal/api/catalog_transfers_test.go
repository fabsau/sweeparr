package api_test

import (
	"encoding/json"
	"testing"

	"github.com/fabsau/sweeparr/internal/db"
)

func TestCatalogTransferAPIAndExportsKeepLedgerAfterHistoryClear(t *testing.T) {
	server, client, database := newTestServer(t)
	setup := postJSON(t, client, server.URL+"/api/auth/setup", map[string]any{"username": "review", "password": "Strong-Plex-Password-987!"}, nil)
	if setup.StatusCode != 200 {
		t.Fatal(setup.StatusCode)
	}
	setup.Body.Close()
	if err := database.UpsertItems("default", []db.MediaItem{{Key: "movie", Library: "Movies", Kind: "movie", Title: "Movie", Status: "complete"}}); err != nil {
		t.Fatal(err)
	}
	for _, job := range []db.UploadJob{{ItemKey: "movie", Library: "Movies", Path: "one", Identity: "one", Status: "uploaded", Bytes: 100}, {ItemKey: "movie", Library: "Movies", Path: "two", Identity: "two", Status: "retry", Bytes: 200, NextAt: 2000000000}, {ItemKey: "other", Library: "Other", Path: "three", Identity: "three", Status: "queued"}} {
		if _, err := database.AddUpload("default", job); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.ClearActivityHistory("default"); err != nil {
		t.Fatal(err)
	}
	base := server.URL + "/api/servers/default"
	for _, path := range []string{"/items?status=transfer:retry", "/export?format=json"} {
		response, err := client.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items []db.MediaItem `json:"items"`
		}
		err = json.NewDecoder(response.Body).Decode(&page)
		response.Body.Close()
		if err != nil || response.StatusCode != 200 || len(page.Items) != 1 || page.Items[0].Transfer == nil || page.Items[0].Transfer.Total != 2 {
			t.Fatalf("%s: %+v %v", path, page, err)
		}
	}
	response, err := client.Get(base + "/groups")
	if err != nil {
		t.Fatal(err)
	}
	var groups db.GroupPage
	err = json.NewDecoder(response.Body).Decode(&groups)
	response.Body.Close()
	if err != nil || len(groups.Groups) != 1 || groups.Groups[0].Transfer == nil {
		t.Fatal(groups, err)
	}
	response, err = client.Get(base + "/uploads?item_key=movie&include_hidden=true")
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []db.UploadJob `json:"items"`
		Total int            `json:"total"`
	}
	err = json.NewDecoder(response.Body).Decode(&page)
	response.Body.Close()
	if err != nil || page.Total != 2 || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	for _, job := range page.Items {
		if job.ItemKey != "movie" || (job.Status == "uploaded" && job.CanRetry) {
			t.Fatalf("invalid job API result: %+v", job)
		}
	}
}
