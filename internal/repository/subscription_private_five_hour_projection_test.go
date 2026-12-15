//go:build unit

package repository

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
	"github.com/stretchr/testify/require"
)

func TestSubscriptionEntProjectionWithoutPrivateFiveHour(t *testing.T) {
	for _, columns := range [][]string{group.Columns, usersubscription.Columns} {
		for _, column := range columns {
			require.False(t, strings.HasPrefix(column, "five_hour_"), "private column in Ent default SELECT: %s", column)
		}
	}
}
