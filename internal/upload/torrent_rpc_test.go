package upload

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/fabsau/sweeparr/internal/config"
)

func TestTransmissionLimits(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprint(legacy), func(t *testing.T) {
			speed, enabled := transmissionFields("upload", legacy)
			value, limited := int64(7), true
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/transmission/rpc" {
					http.NotFound(w, r)
					return
				}
				if r.Header.Get("X-Transmission-Session-Id") != "mock-session" {
					w.Header().Set("X-Transmission-Session-Id", "mock-session")
					w.WriteHeader(http.StatusConflict)
					return
				}
				var req struct {
					Method    string                     `json:"method"`
					Params    map[string]json.RawMessage `json:"params"`
					Arguments map[string]json.RawMessage `json:"arguments"`
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fields := req.Params
				if legacy {
					fields = req.Arguments
				}
				get, set := "session_get", "session_set"
				if legacy {
					get, set = "session-get", "session-set"
				}
				var result map[string]any
				switch req.Method {
				case get:
					result = map[string]any{speed: value, enabled: limited}
				case set:
					_ = json.Unmarshal(fields[speed], &value)
					_ = json.Unmarshal(fields[enabled], &limited)
					result = map[string]any{}
				default:
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				res := map[string]any{"jsonrpc": "2.0", "id": 1, "result": result}
				if legacy {
					res = map[string]any{"result": "success", "arguments": result, "tag": 1}
				}
				_ = json.NewEncoder(w).Encode(res)
			}))
			defer server.Close()
			filename := filepath.Join(t.TempDir(), "password")
			if err := os.WriteFile(filename, []byte("example-secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			client := config.DownloadClient{Kind: "transmission", URL: server.URL, SecretFile: filename}
			for _, target := range []int64{7000, 12000, 0} {
				if err := SetDownloadLimit(t.Context(), client, "upload", target); err != nil {
					t.Fatal(err)
				}
				actual, err := DownloadLimit(t.Context(), client, "upload")
				if err != nil || actual != target {
					t.Fatalf("want %d, received %d (%v)", target, actual, err)
				}
			}
		})
	}
}
