package spec_test

import (
	"testing"

	"bearing.example/adapters/openapi/spec"
)

func TestLooksSecretMatchesEachSegmentCaseInsensitivelyAfterSplitting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"apiKey", true},
		{"x-api-key", true},
		{"clientSecret", true},
		{"API_KEY", true},
		{"APIKey", true},
		{"private_key", true},
		{"PrivateKey", true},
		{"password", true},
		{"user.Password", true},
		{"metadata.authToken", true},
		{"spec.containers[].env", true},
		{"args", true},
		{"credentials", true},
		{"AUTH", true},
		{"accessKey", true},
		{"ssh_key", true},
		{"signingKey", true},
		{"session-key", true},
		{"passphrase", true},
		{"jwt", true},
		{"Cookie", true},
		{"dsn", true},
		{"pwd", true},
		{"bearer", true},
		{"authentication", true},
		{"apikey", true},
		{"imagePullSecrets", true},
		{"author", false},
		{"authors", false},
		{"monkey", false},
		{"keyboard", false},
		{"tokenizer", false},
		{"environment", false},
		{"name", false},
		{"metadata.labels.team", false},
		{"public_key_id", false},
		{"api", false},
		{"key", false},
		{"keyed", false},
		{"hotkey", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := spec.LooksSecret(tc.name); got != tc.want {
				t.Errorf("LooksSecret(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
