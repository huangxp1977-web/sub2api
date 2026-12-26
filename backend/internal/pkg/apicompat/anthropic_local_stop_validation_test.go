package apicompat

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicLocalStopValidation(t *testing.T) {
	const badItem = "each stop sequence must be nonempty UTF-8 and no longer than 1024 bytes on this route"
	for _, tc := range []struct {
		name, message string
		stops         []string
	}{
		{"absent", "", nil},
		{"at_boundary", "", []string{strings.Repeat("界", 341) + "!"}},
		{"empty", badItem, []string{"STOP", ""}},
		{"bad_utf8", badItem, []string{string([]byte{0xff})}},
		{"too_long", badItem, []string{strings.Repeat("界", 342)}},
		{"too_many", "stop_sequences supports at most 32 sequences on this route", make([]string, 33)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAnthropicLocalStopSequences(tc.stops)
			if tc.message == "" {
				require.NoError(t, err)
			} else {
				require.EqualError(t, err, tc.message)
			}
		})
	}
}
