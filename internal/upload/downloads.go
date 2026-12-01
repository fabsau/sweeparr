package upload

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/fabsau/sweeparr/internal/config"
)

func clientSecret(filename string) (string, error) {
	file, err := config.ReadBoundedRegularFile(filename, config.MaxSecretFileBytes)
	if err != nil {
		return "", errors.New("client credential file could not be read")
	}
	secret, err := config.ValidateSecretValue(string(file), "client credential")
	if err != nil || secret == "" {
		return "", errors.New("client credential is invalid")
	}
	return secret, nil
}

func clientRequest(ctx context.Context, method, endpoint, bearer string, body url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(body.Encode()))
	if err != nil {
		return nil, errors.New("invalid download client request")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := integrationHTTP.Do(req)
	if err != nil {
		return nil, errors.New("download client is unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("download client rejected the request")
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<10))
}

func downloadLimit(raw string) (int64, error) {
	n, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(raw), `"`), 10, 64)
	if err != nil || n < -1 {
		return 0, errors.New("download client returned an invalid limit")
	}
	return max(0, n), nil
}

func DownloadLimit(ctx context.Context, client config.DownloadClient, direction string) (int64, error) {
	secret, err := clientSecret(client.SecretFile)
	if err != nil {
		return 0, err
	}
	switch client.Kind {
	case "qbittorrent":
		b, err := qbittorrentCall(ctx, client, secret, http.MethodGet, direction+"Limit", nil)
		if err != nil {
			return 0, err
		}
		return downloadLimit(string(b))
	case "transmission":
		rate, _, err := transmissionLimit(ctx, client, secret, direction)
		return rate, err
	case "deluge":
		value, err := delugeCall(ctx, client, secret, "core.get_config_value", []any{"max_" + direction + "_speed"})
		if err != nil {
			return 0, err
		}
		var rate float64
		if len(value) == 0 || string(value) == "null" || json.Unmarshal(value, &rate) != nil || rate < -1 || rate > 1<<30 {
			return 0, errors.New("Deluge returned an invalid bandwidth limit")
		}
		return int64(max(0, rate) * 1024), nil
	case "rdtclient":
		return rdtLimit(ctx, client, secret)
	case "sabnzbd":
		q := url.Values{"mode": {"queue"}, "limit": {"1"}, "output": {"json"}, "apikey": {secret}}
		b, err := clientRequest(ctx, http.MethodGet, client.URL+"/api?"+q.Encode(), "", nil)
		if err != nil {
			return 0, err
		}
		var payload struct {
			Queue struct {
				Limit json.RawMessage `json:"speedlimit_abs"`
			} `json:"queue"`
		}
		if json.Unmarshal(b, &payload) != nil {
			return 0, errors.New("SABnzbd returned invalid queue data")
		}
		return downloadLimit(string(payload.Queue.Limit))
	default:
		return 0, errors.New("unsupported download client")
	}
}

func SetDownloadLimit(ctx context.Context, client config.DownloadClient, direction string, bytesPerSecond int64) error {
	secret, err := clientSecret(client.SecretFile)
	if err != nil {
		return err
	}
	switch client.Kind {
	case "qbittorrent":
		endpoint := "setDownloadLimit"
		if direction == "upload" {
			endpoint = "setUploadLimit"
		}
		_, err := qbittorrentCall(ctx, client, secret, http.MethodPost, endpoint,
			url.Values{"limit": {strconv.FormatInt(bytesPerSecond, 10)}})
		return err
	case "transmission":
		_, legacy, err := transmissionLimit(ctx, client, secret, direction)
		if err != nil {
			return err
		}
		speed, enabled := transmissionFields(direction, legacy)
		fields := map[string]any{enabled: bytesPerSecond > 0}
		if bytesPerSecond > 0 {
			fields[speed] = max(1, bytesPerSecond/1000)
		}
		_, err = transmissionCall(ctx, client, secret, "session_set", fields, legacy)
		return err
	case "deluge":
		rate := float64(-1)
		if bytesPerSecond > 0 {
			rate = float64(bytesPerSecond) / 1024
		}
		_, err := delugeCall(ctx, client, secret, "core.set_config", []any{map[string]float64{"max_" + direction + "_speed": rate}})
		return err
	case "rdtclient":
		return setRDTLimit(ctx, client, secret, bytesPerSecond)
	case "sabnzbd":
		value := "0"
		if bytesPerSecond > 0 {
			value = strconv.FormatFloat(float64(bytesPerSecond)/1024, 'f', 6, 64) + "K"
		}
		form := url.Values{"mode": {"config"}, "name": {"speedlimit"}, "value": {value}, "output": {"json"}, "apikey": {secret}}
		b, err := clientRequest(ctx, http.MethodPost, client.URL+"/api", "", form)
		if err != nil {
			return err
		}
		var result struct {
			Status bool `json:"status"`
		}
		if json.Unmarshal(b, &result) != nil || !result.Status {
			return errors.New("SABnzbd did not accept the speed limit")
		}
		return nil
	default:
		return errors.New("unsupported download client")
	}
}
