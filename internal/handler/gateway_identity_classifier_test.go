package handler

import "testing"

func TestIdentityClassifierDecision(t *testing.T) {
	for _, tc := range []struct{ label, failure, want string }{
		{"direct_identity", "", "direct_identity"},
		{"other", "", "semantic_other"},
		{"uncertain", "", "semantic_uncertain"},
		{"direct_answer", "", "classifier_response_invalid"},
		{"direct_identity", "classifier_transport_failure", "classifier_transport_failure"},
	} {
		if got := identityClassificationDecision(tc.label, tc.failure); got != tc.want {
			t.Errorf("identityClassificationDecision(%q, %q) = %q, want %q", tc.label, tc.failure, got, tc.want)
		}
	}
}
