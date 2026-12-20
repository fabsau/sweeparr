package upload

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoveryDoesNotTurnStatusErrorsIntoNewWork(t *testing.T) {
	for _, scenario := range []string{"status unavailable", "duplicate group", "instance changed", "unfinished prior task"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/job/list":
					io.WriteString(w, `{"runningIds":[1,2],"executeId":"instance"}`)
				case "/job/status":
					if scenario == "unfinished prior task" {
						io.WriteString(w, `{"finished":false,"group":"sweeparr-server-old","executeId":"instance"}`)
						return
					}
					if scenario == "status unavailable" {
						w.WriteHeader(503)
						return
					}
					if scenario == "instance changed" {
						io.WriteString(w, `{"finished":false,"group":"ours","executeId":"new"}`)
						return
					}
					io.WriteString(w, `{"finished":false,"group":"ours","executeId":"instance"}`)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
			}))
			defer server.Close()
			client := &Client{url: server.URL}
			if _, err := client.ExclusiveRunning(t.Context(), "ours", "sweeparr-server-"); err == nil {
				t.Fatal("uncertain or duplicate running job was treated as safe to start")
			}
		})
	}
}

func TestStopGroupWaitsForActualCompletion(t *testing.T) {
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job/stopgroup":
			io.WriteString(w, `{}`)
		case "/job/list":
			if polls.Add(1) < 3 {
				io.WriteString(w, `{"runningIds":[1],"executeId":"instance"}`)
			} else {
				io.WriteString(w, `{"runningIds":[],"executeId":"instance"}`)
			}
		case "/job/status":
			io.WriteString(w, `{"finished":false,"group":"ours","executeId":"instance"}`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client := &Client{url: server.URL}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := client.StopGroup(ctx, "ours"); err != nil {
		t.Fatal(err)
	}
	if polls.Load() != 3 {
		t.Fatal("cancellation was accepted before the remote job finished")
	}
}
