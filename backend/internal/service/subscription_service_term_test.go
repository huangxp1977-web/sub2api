package service

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestServiceTermCalendarMonthClamp(t *testing.T) {
	for _, pair := range [][2]string{{"2026-01-31T12:00:00Z", "2026-02-28T12:00:00Z"}, {"2028-01-31T12:00:00Z", "2028-02-29T12:00:00Z"}, {"2026-11-11T03:00:00Z", "2026-12-11T03:00:00Z"}} {
		start, err := time.Parse(time.RFC3339, pair[0])
		require.NoError(t, err)
		require.Equal(t, pair[1], calendarMonthEnd(start).Format(time.RFC3339))
	}
}
