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
		b, err := clientRequest(ctx, http.MethodGet, client.URL+"/api/v2/transfer/"+direction+"Limit", secret, nil)
		if err != nil {
			return 0, err
		}
		return downloadLimit(string(b))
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
		_, err := clientRequest(ctx, http.MethodPost, client.URL+"/api/v2/transfer/"+endpoint, secret,
			url.Values{"limit": {strconv.FormatInt(bytesPerSecond, 10)}})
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
