package upload

import "testing"

func TestAccountFailureScopes(t *testing.T) {
	tests := []struct{ detail, reason, scope string }{
		{"googleapi: Error 403: User rate limit exceeded., userRateLimitExceeded", "upload_quota", "account"},
		{"User Rate Limit Exceeded, userRateLimitExceeded", "account_rate_limit", "account"},
		{"quotaExceeded", "upload_quota", "account"}, {"uploadQuotaExceeded", "upload_quota", "account"},
		{"rateLimitExceeded", "request_limit", "pool"}, {"HTTP 429", "request_limit", "pool"},
		{"storageQuotaExceeded", "destination_limit", "pool"}, {"teamDriveFileLimitExceeded", "destination_limit", "pool"},
		{"downloadQuotaExceeded", "source_limit", "pool"}, {"dailyLimitExceeded", "project_limit", "pool"},
		{"invalid_grant", "authentication", "account"},
		{"HTTP 403 Forbidden", "", ""}, {"permissionDenied", "", ""}, {"connection reset by peer", "", ""},
	}
	for _, test := range tests {
		t.Run(test.detail, func(t *testing.T) {
			got := ClassifyAccountFailure(test.detail)
			if test.reason == "" {
				if got != nil {
					t.Fatal("unrelated error classified as blocked account", got)
				}
				return
			}
			if got == nil || got.Reason != test.reason || got.Scope != test.scope {
				t.Fatal(got)
			}
		})
	}
}
