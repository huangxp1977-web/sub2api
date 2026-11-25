package repository

import "testing"

func TestParseClaudeProfilePlanType(t *testing.T) {
	cases := []struct {
		name, body, want string
		wantError bool
	}{
		{"pro", `{"account":{"has_claude_pro":true,"has_claude_max":false}}`, "pro", false},
		{"max", `{"account":{"has_claude_pro":false,"has_claude_max":true}}`, "max", false},
		{"max_precedence", `{"account":{"has_claude_pro":true,"has_claude_max":true}}`, "max", false},
		{"both_false_unknown", `{"account":{"has_claude_pro":false,"has_claude_max":false}}`, "", false},
		{"missing_account", `{}`, "", false},
		{"missing_pro", `{"account":{"has_claude_max":true}}`, "", false},
		{"missing_max", `{"account":{"has_claude_pro":true}}`, "", false},
		{"null_flag", `{"account":{"has_claude_pro":true,"has_claude_max":null}}`, "", false},
		{"string_not_boolean", `{"account":{"has_claude_pro":"true","has_claude_max":false}}`, "", true},
		{"number_not_boolean", `{"account":{"has_claude_pro":1,"has_claude_max":false}}`, "", true},
		{"invalid_json", `{`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseClaudeProfilePlanType([]byte(tc.body))
			if got != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("got %q, error=%v; want %q, error=%v", got, err, tc.want, tc.wantError)
			}
		})
	}
}
