package handler

import (
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// supplyFailureAllowsHandback reports whether a Claude-supply attempt that
// already failed upstream can still resume on the ordinary route. It mirrors
// the confirmed-empty handback rule: nothing the customer could see may have
// been written, except gateway queue heartbeats that belong to the wait path.
func supplyFailureAllowsHandback(purpose string, reasoning bool, err error, writeStarted, streamStarted, heartbeatOnly, canceled bool) bool {
	if canceled || err == nil {
		return false
	}
	if !errors.Is(err, service.ErrClaudeSupplyNativeStatus) && !errors.Is(err, service.ErrClaudeSupplyNativeTransport) {
		return false
	}
	if purpose != service.ClaudeSupplyIdentityPurpose && !reasoning {
		return false
	}
	if !writeStarted {
		return true
	}
	return streamStarted && heartbeatOnly
}
