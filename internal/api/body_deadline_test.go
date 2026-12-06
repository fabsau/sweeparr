package api

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBodyDeadlineDoesNotTerminateSSE(t *testing.T) {
	const deadline = 100 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("POST /body", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "request body timed out", http.StatusRequestTimeout)
		}
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := http.NewResponseController(w)
		for index := range 3 {
			_, _ = fmt.Fprintf(w, "data: %d\n\n", index)
			_ = flusher.Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(deadline):
			}
		}
	})

	server := httptest.NewServer(bodyLimitMiddleware(1024, deadline)(mux))
	defer server.Close()
	client := &http.Client{Timeout: 4 * time.Second}
	reader, writer := io.Pipe()
	defer writer.Close()
	go func() { _, _ = io.WriteString(writer, "{") }()
	response, err := client.Post(server.URL+"/body", "application/json", reader)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("expected a body timeout, received %d", response.StatusCode)
	}
	stream, err := client.Get(server.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	output := bufio.NewScanner(stream.Body)
	for index := range 3 {
		if !output.Scan() || output.Text() != fmt.Sprintf("data: %d", index) || !output.Scan() {
			t.Fatalf("SSE stopped at message %d: %v", index, output.Err())
		}
	}
}
