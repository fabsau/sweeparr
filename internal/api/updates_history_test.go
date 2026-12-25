package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabsau/sweeparr/internal/db"
)

type historyTransport func(*http.Request) (*http.Response, error)

func (f historyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReleaseHistoryChannelsCacheAndOfflineGate(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	old := releaseClient
	defer func() { releaseClient = old; clearReleaseHistory() }()
	calls := 0
	releaseClient = &http.Client{Transport: historyTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		body := `[{"tag_name":"0.9.4-dev.1","body":"dev notes"},{"tag_name":"0.9.4-nightly.2","body":"nightly notes"},{"tag_name":"v0.9.3","body":"stable notes"},{"tag_name":"0.9.4-dev.2","draft":true}]`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	clearReleaseHistory()
	if entries, err := releaseHistory(context.Background(), database, "stable"); err != nil || len(entries) != 0 || calls != 0 {
		t.Fatal("offline gate made a request", err)
	}
	if err := database.SetAppSetting("update_check_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	for _, channel := range []string{"stable", "dev", "nightly", "stable", "dev"} {
		entries, err := releaseHistory(context.Background(), database, channel)
		if err != nil || len(entries) != 1 || releaseChannel(entries[0].Version) != channel {
			t.Fatalf("%s: %v %v", channel, entries, err)
		}
	}
	if calls != 3 {
		t.Fatal("channel cache missed", calls)
	}
	clearReleaseHistory()
	calls = 0
	releaseClient = &http.Client{Transport: historyTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var body string
		if r.URL.Query().Get("page") == "1" {
			items := []string{}
			for i := range 30 {
				items = append(items, fmt.Sprintf(`{"tag_name":"0.9.4-dev.%d"}`, i+1))
			}
			body = "[" + strings.Join(items, ",") + "]"
		} else {
			body = `[{"tag_name":"0.9.3"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	entries, err := releaseHistory(context.Background(), database, "stable")
	if err != nil || len(entries) != 1 || calls != 2 {
		t.Fatal("stable history hidden behind prereleases", calls, entries, err)
	}
}
