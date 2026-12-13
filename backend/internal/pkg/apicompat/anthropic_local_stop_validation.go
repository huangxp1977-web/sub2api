package apicompat

import (
	"errors"
	"unicode/utf8"
)

const (
	maxLocalStopSequences = 32
	maxLocalStopBytes     = 1024
)

// ValidateAnthropicLocalStopSequences checks the local Responses bridge's stop
// parameters without constructing the response filter.
func ValidateAnthropicLocalStopSequences(stops []string) error {
	if len(stops) > maxLocalStopSequences {
		return errors.New("stop_sequences supports at most 32 sequences on this route")
	}
	for _, s := range stops {
		if len(s) == 0 || len(s) > maxLocalStopBytes || !utf8.ValidString(s) {
			return errors.New("each stop sequence must be nonempty UTF-8 and no longer than 1024 bytes on this route")
		}
	}
	return nil
}
