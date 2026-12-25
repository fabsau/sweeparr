package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"

	"github.com/fabsau/sweeparr/internal/config"
)

func torrentCookieClient() *http.Client {
	client := *integrationHTTP
	client.Jar, _ = cookiejar.New(nil)
	return &client
}

func qbittorrentCall(ctx context.Context, cfg config.DownloadClient, secret, method, name string, form url.Values) ([]byte, error) {
	if cfg.Username == "" {
		return clientRequest(ctx, method, cfg.URL+"/api/v2/transfer/"+name, secret, form)
	}
	client := torrentCookieClient()
	origin, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, errors.New("invalid qBittorrent URL")
	}
	send := func(verb, endpoint string, payload url.Values) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, verb, cfg.URL+endpoint, strings.NewReader(payload.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Referer", origin.Scheme+"://"+origin.Host+"/")
		if payload != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, errors.New("qBittorrent is unavailable")
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, errors.New("qBittorrent rejected the request")
		}
		return io.ReadAll(io.LimitReader(res.Body, 512<<10))
	}
	login, err := send(http.MethodPost, "/api/v2/auth/login", url.Values{"username": {cfg.Username}, "password": {secret}})
	if err != nil || strings.TrimSpace(string(login)) != "Ok." {
		return nil, errors.New("qBittorrent login failed")
	}
	return send(method, "/api/v2/transfer/"+name, form)
}

func delugeCall(ctx context.Context, cfg config.DownloadClient, secret, method string, params []any) (json.RawMessage, error) {
	client := torrentCookieClient()
	endpoint := strings.TrimRight(cfg.URL, "/")
	if !strings.HasSuffix(endpoint, "/json") {
		endpoint += "/json"
	}
	send := func(method string, args []any) (json.RawMessage, error) {
		body, err := json.Marshal(map[string]any{"method": method, "params": args, "id": 1})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return nil, errors.New("Deluge is unavailable")
		}
		defer res.Body.Close()
		var result struct {
			Value json.RawMessage `json:"result"`
			Error json.RawMessage `json:"error"`
		}
		if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 512<<10)).Decode(&result) != nil ||
			(len(result.Error) != 0 && string(result.Error) != "null") {
			return nil, errors.New("Deluge rejected the RPC request")
		}
		return result.Value, nil
	}
	login, err := send("auth.login", []any{secret})
	if err != nil || string(login) != "true" {
		return nil, errors.New("Deluge login failed")
	}
	return send(method, params)
}

func transmissionCall(ctx context.Context, cfg config.DownloadClient, secret, method string, fields map[string]any, legacy bool) (map[string]json.RawMessage, error) {
	endpoint := strings.TrimRight(cfg.URL, "/")
	if !strings.HasSuffix(endpoint, "/rpc") {
		endpoint += "/transmission/rpc"
	}
	payload := map[string]any{"jsonrpc": "2.0", "method": method, "params": fields, "id": 1}
	if legacy {
		payload = map[string]any{"method": strings.ReplaceAll(method, "_", "-"), "arguments": fields, "tag": 1}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	session := ""
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(cfg.Username, secret)
		req.Header.Set("Content-Type", "application/json")
		if session != "" {
			req.Header.Set("X-Transmission-Session-Id", session)
		}
		res, err := integrationHTTP.Do(req)
		if err != nil {
			return nil, errors.New("Transmission is unavailable")
		}
		if res.StatusCode == http.StatusConflict {
			session = res.Header.Get("X-Transmission-Session-Id")
			_ = res.Body.Close()
			if session != "" {
				continue
			}
			return nil, errors.New("Transmission returned an invalid RPC session")
		}
		var response struct {
			Result    json.RawMessage            `json:"result"`
			Arguments map[string]json.RawMessage `json:"arguments"`
			Error     json.RawMessage            `json:"error"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, 512<<10)).Decode(&response)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil {
			break
		}
		if legacy {
			if string(response.Result) == `"success"` {
				return response.Arguments, nil
			}
		} else if len(response.Error) == 0 || string(response.Error) == "null" {
			var values map[string]json.RawMessage
			if json.Unmarshal(response.Result, &values) == nil {
				return values, nil
			}
		}
		break
	}
	return nil, errors.New("Transmission rejected the RPC request")
}

func transmissionFields(direction string, legacy bool) (string, string) {
	suffix := "down"
	if direction == "upload" {
		suffix = "up"
	}
	speed := "speed_limit_" + suffix
	enabled := speed + "_enabled"
	if legacy {
		speed, enabled = strings.ReplaceAll(speed, "_", "-"), strings.ReplaceAll(enabled, "_", "-")
	}
	return speed, enabled
}

func transmissionLimit(ctx context.Context, cfg config.DownloadClient, secret, direction string) (int64, bool, error) {
	for _, legacy := range []bool{false, true} {
		speed, enabled := transmissionFields(direction, legacy)
		values, err := transmissionCall(ctx, cfg, secret, "session_get", map[string]any{"fields": []string{speed, enabled}}, legacy)
		if err != nil {
			continue
		}
		if string(values[enabled]) == "false" {
			return 0, legacy, nil
		}
		if string(values[enabled]) == "true" {
			n, err := downloadLimit(string(values[speed]))
			if err == nil && n <= math.MaxInt64/1000 {
				return n * 1000, legacy, nil
			}
		}
	}
	return 0, false, errors.New("Transmission returned invalid speed limits")
}
