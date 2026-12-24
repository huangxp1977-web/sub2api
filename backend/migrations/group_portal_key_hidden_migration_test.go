package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGroupPortalKeyHiddenMigration(t *testing.T) {
	content, err := FS.ReadFile("255_group_portal_key_hidden.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "ALTER TABLE groups ADD COLUMN IF NOT EXISTS portal_key_hidden BOOLEAN NOT NULL DEFAULT FALSE")
}
