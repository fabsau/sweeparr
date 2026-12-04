package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestActivityAndPauseAllRoutes(t *testing.T) {
	server, client, _ := newTestServer(t)
	setup := postJSON(t, client, server.URL+"/api/auth/setup", map[string]any{"username": "review", "password": "Strong-Plex-Password-987!"}, nil)
	if setup.StatusCode != 200 {
		t.Fatal("setup", setup.StatusCode)
	}
	setup.Body.Close()
	response, err := client.Get(server.URL + "/api/servers")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Servers []struct {
			ID string `json:"id"`
		} `json:"servers"`
	}
	if err = json.NewDecoder(response.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if len(list.Servers) == 0 {
		t.Fatal("no server")
	}
	base := server.URL + "/api/servers/" + list.Servers[0].ID
	for _, paused := range []bool{true, false} {
		result := postJSON(t, client, base+"/control/pause-all", map[string]any{"paused": paused}, nil)
		if result.StatusCode != http.StatusOK {
			t.Fatal("pause all", result.StatusCode)
		}
		var status struct {
			Daemon struct {
				Paused bool `json:"paused"`
			} `json:"daemon"`
			Uploads struct {
				Paused bool `json:"paused"`
			} `json:"uploads"`
		}
		if err = json.NewDecoder(result.Body).Decode(&status); err != nil {
			t.Fatal(err)
		}
		result.Body.Close()
		if status.Daemon.Paused != paused || status.Uploads.Paused != paused {
			t.Fatal("engine states diverged", status)
		}
	}
	for _, path := range []string{"/activity/operations", "/activity/operations?view=history", "/activity/operations?selection=true", "/activity/operations/export?format=json"} {
		result, err := client.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		if result.StatusCode != 200 {
			t.Fatal(path, result.StatusCode)
		}
		result.Body.Close()
	}
	invalid := postJSON(t, client, base+"/control/pause-all", map[string]any{}, nil)
	defer invalid.Body.Close()
	if invalid.StatusCode != 400 {
		t.Fatal("missing paused accepted", invalid.StatusCode)
	}
}
