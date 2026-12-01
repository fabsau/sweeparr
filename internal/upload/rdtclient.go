package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"

	"github.com/fabsau/sweeparr/internal/config"
)

func rdtRequest(ctx context.Context, client *http.Client, method, endpoint string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.New("invalid RDTClient request")
	}
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, errors.New("invalid RDTClient request")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("RDTClient is unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return nil, errors.New("RDTClient rejected the request")
	}
	return io.ReadAll(io.LimitReader(res.Body, 512<<10))
}

func rdtSession(ctx context.Context, cfg config.DownloadClient, password string) (*http.Client, error) {
	session := *integrationHTTP
	session.Jar, _ = cookiejar.New(nil)
	_, err := rdtRequest(ctx, &session, http.MethodPost, cfg.URL+"/Api/Authentication/Login",
		map[string]string{"userName": cfg.Username, "password": password})
	return &session, err
}

const rdtSpeed = "DownloadClient:MaxSpeed"

func rdtLimit(ctx context.Context, cfg config.DownloadClient, password string) (int64, error) {
	session, err := rdtSession(ctx, cfg, password)
	if err != nil {
		return 0, err
	}
	response, err := rdtRequest(ctx, session, http.MethodGet, cfg.URL+"/Api/Settings", nil)
	if err != nil {
		return 0, err
	}
	var settings []struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	if json.Unmarshal(response, &settings) != nil {
		return 0, errors.New("RDTClient returned invalid settings")
	}
	var rate, downloader *int64
	for _, setting := range settings {
		if setting.Key != rdtSpeed && setting.Key != "DownloadClient:Client" {
			continue
		}
		n, err := downloadLimit(string(setting.Value))
		if err != nil {
			return 0, err
		}
		if setting.Key == rdtSpeed {
			rate = &n
		} else {
			downloader = &n
		}
	}
	if rate == nil || downloader == nil || *downloader != 0 {
		return 0, errors.New("RDTClient bandwidth management requires the Bezzad downloader")
	}
	return *rate * (1024 * 1024), nil
}

func setRDTLimit(ctx context.Context, cfg config.DownloadClient, password string, limit int64) error {
	session, err := rdtSession(ctx, cfg, password)
	if err != nil {
		return err
	}
	_, err = rdtRequest(ctx, session, http.MethodPut, cfg.URL+"/Api/Settings",
		[]map[string]any{{"key": rdtSpeed, "value": limit / (1024 * 1024)}})
	return err
}
