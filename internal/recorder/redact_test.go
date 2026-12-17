package recorder

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	cases := []struct {
		in      string
		leak    string
		keepTxt string
	}{
		{`curl -H "Authorization: Bearer abcdef1234567890xyz" http://x/api`, "abcdef1234567890xyz", "curl -H"},
		{`PGPASSWORD=S3cretPass psql -h db -U app`, "S3cretPass", "psql -h db"},
		{`export ANTHROPIC_AUTH_TOKEN=fake_token-For_Redaction_Test_Only`, "fake_token-For_Redaction_Test_Only", "export"},
		{`{"api_key": "AbCdEf123456"}`, "AbCdEf123456", "api_key"},
		{`postgres://app:hunter22@10.0.0.1:5432/db`, "hunter22", "postgres://app:"},
		{`key sk-proj1234567890abcdefghij end`, "567890abcdefghij", "key sk-"},
	}
	for _, tc := range cases {
		got := Redact(tc.in)
		if strings.Contains(got, tc.leak) {
			t.Fatalf("Redact(%q) = %q still leaks %q", tc.in, got, tc.leak)
		}
		if !strings.Contains(got, tc.keepTxt) {
			t.Fatalf("Redact(%q) = %q lost context %q", tc.in, got, tc.keepTxt)
		}
	}
	if got := TruncateText("go test ./internal/... -run TestX", 100); got != "go test ./internal/... -run TestX" {
		t.Fatalf("normal command should not be altered: %q", got)
	}
}
