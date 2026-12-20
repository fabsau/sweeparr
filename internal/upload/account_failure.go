package upload

import "strings"

// Only reason codes leave the integration boundary. Never store provider error
// text: it can contain URLs, credentials or other sensitive request details.
type AccountFailure struct {
	Reason string
	Scope  string
}

func (f *AccountFailure) Error() string { return "rclone account policy: " + f.Reason }

func ClassifyAccountFailure(detail string) *AccountFailure {
	lower := strings.ToLower(detail)
	has := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(lower, word) {
				return true
			}
		}
		return false
	}
	switch {
	case has("storagequotaexceeded", "teamdrivefilelimitexceeded", "shareddrivefilelimitexceeded", "activeitemcreationlimitexceeded"):
		return &AccountFailure{Reason: "destination_limit", Scope: "pool"}
	case has("downloadquotaexceeded"):
		return &AccountFailure{Reason: "source_limit", Scope: "pool"}
	case has("dailylimitexceeded", "project quota", "projectquotaexceeded"):
		return &AccountFailure{Reason: "project_limit", Scope: "pool"}
	case has("userratelimitexceeded"):
		// Match rclone's documented, explicitly heuristic upload-limit detection.
		if has("user rate limit exceeded.") {
			return &AccountFailure{Reason: "upload_quota", Scope: "account"}
		}
		return &AccountFailure{Reason: "account_rate_limit", Scope: "account"}
	case has("ratelimitexceeded", "too many requests", "http 429", "status code: 429"):
		return &AccountFailure{Reason: "request_limit", Scope: "pool"}
	case has("uploadquotaexceeded", "quotaexceeded", "upload limit"):
		return &AccountFailure{Reason: "upload_quota", Scope: "account"}
	case has("invalid_grant", "invalid_client", "unauthorized_client", "invalidcredentials", "invalid jwt", "service account has been disabled"):
		return &AccountFailure{Reason: "authentication", Scope: "account"}
	}
	return nil
}
