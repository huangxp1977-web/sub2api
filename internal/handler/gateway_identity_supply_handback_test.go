//go:build unit

package handler

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestSupplyFailureAllowsHandback(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		purpose                                string
		reasoning                              bool
		err                                    error
		writeStarted, streamStarted, heartbeat bool
		canceled                               bool
		want                                   bool
	}{
		{name: "identity_status_failure_unwritten", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyNativeStatus, want: true},
		{name: "identity_transport_failure_wrapped", purpose: service.ClaudeSupplyIdentityPurpose, err: fmt.Errorf("native send: %w", service.ErrClaudeSupplyNativeTransport), want: true},
		{name: "reasoning_failure_unwritten", purpose: service.ClaudeSupplyIdentityPurpose, reasoning: true, err: service.ErrClaudeSupplyNativeTransport, want: true},
		{name: "identity_heartbeat_only", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyNativeStatus, writeStarted: true, streamStarted: true, heartbeat: true, want: true},
		{name: "identity_business_bytes_written", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyNativeStatus, writeStarted: true, streamStarted: true, want: false},
		{name: "identity_non_stream_written", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyNativeStatus, writeStarted: true, want: false},
		{name: "customer_denied_not_handback", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyCustomerDenied, want: false},
		{name: "confirmed_empty_not_handback", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyConfirmedEmpty, want: false},
		{name: "no_error", purpose: service.ClaudeSupplyIdentityPurpose, want: false},
		{name: "svg_purpose_unchanged", purpose: service.ClaudeSupplySVGPurpose, err: service.ErrClaudeSupplyNativeStatus, want: false},
		{name: "canceled_client", purpose: service.ClaudeSupplyIdentityPurpose, err: service.ErrClaudeSupplyNativeStatus, canceled: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := supplyFailureAllowsHandback(tc.purpose, tc.reasoning, tc.err, tc.writeStarted, tc.streamStarted, tc.heartbeat, tc.canceled)
			if got != tc.want {
				t.Fatalf("supplyFailureAllowsHandback() = %v, want %v", got, tc.want)
			}
		})
	}
	if !errors.Is(service.ErrClaudeSupplyNativeStatus, service.ErrClaudeSupplyNativeStatus) {
		t.Fatal("errors.Is must see the native status sentinel")
	}
}
