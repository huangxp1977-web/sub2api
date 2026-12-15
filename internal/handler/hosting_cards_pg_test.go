package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/hosting"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestHostingCardsHandlersPostgres(t *testing.T) {
	dsn := os.Getenv("HOSTING_TEST_DSN")
	if dsn == "" {
		t.Skip("HOSTING_TEST_DSN is required for the isolated PostgreSQL test")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()

	var now time.Time
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT transaction_timestamp()`).Scan(&now))
	effectiveAt := now.Add(-2 * time.Hour).UTC()
	expiresAt := hosting.BeijingCalendarMonthExpiry(effectiveAt)
	var userIDs, cardIDs [2]int64
	for i := range userIDs {
		require.NoError(t, tx.QueryRowContext(ctx, `
			INSERT INTO public.users (email, password_hash) VALUES ($1, 'unused-test-password-hash') RETURNING id`,
			"hosting-cards-"+uuid.NewString()+"@example.invalid").Scan(&userIDs[i]))
		require.NoError(t, tx.QueryRowContext(ctx, `
			INSERT INTO hosting.card (user_id, ordinal, effective_at, expires_at, evidence_ref)
			VALUES ($1, 1, $2, $3, 'test:hosting:cards') RETURNING card_id`,
			userIDs[i], effectiveAt, expiresAt).Scan(&cardIDs[i]))
	}
	fiveHourStart := now.Add(-time.Hour).UTC()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO hosting.card_window
			(card_id, window_kind, starts_at, ends_at, capacity_usd, coverage_status, evidence_ref)
		VALUES ($1, '5h', $3, $4, 30, 'verified', 'test:hosting:cards'),
		       ($1, '7d', $5, $6, 200, 'verified', 'test:hosting:cards'),
		       ($2, '7d', $5, $6, 200, 'unverified', 'test:hosting:cards')`,
		cardIDs[0], cardIDs[1], fiveHourStart, fiveHourStart.Add(hosting.Period5h), effectiveAt, effectiveAt.Add(hosting.Period7d))
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanup, err := db.BeginTx(cleanupCtx, nil)
		require.NoError(t, err)
		defer cleanup.Rollback()
		for _, stmt := range []string{
			`DELETE FROM hosting.card_window WHERE card_id IN ($1, $2)`,
			`DELETE FROM hosting.card WHERE card_id IN ($1, $2)`,
		} {
			_, err := cleanup.ExecContext(cleanupCtx, stmt, cardIDs[0], cardIDs[1])
			require.NoError(t, err)
		}
		_, err = cleanup.ExecContext(cleanupCtx, `DELETE FROM public.users WHERE id IN ($1, $2)`, userIDs[0], userIDs[1])
		require.NoError(t, err)
		require.NoError(t, cleanup.Commit())
	})

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	h := NewSubscriptionHandler(service.NewSubscriptionService(nil, nil, nil, client, nil))
	router := gin.New()
	// Inject the identity normally set by route middleware; the handlers and database path are real.
	router.GET("/user/hosting/cards", func(c *gin.Context) {
		setHostingCardsTestAuth(c, userIDs[0], "user", service.AuditAuthMethodJWT)
	}, h.GetMyHostingCards)
	router.GET("/other/user/hosting/cards", func(c *gin.Context) {
		setHostingCardsTestAuth(c, userIDs[1], "user", service.AuditAuthMethodJWT)
	}, h.GetMyHostingCards)
	router.GET("/admin/users/:id/hosting/cards", func(c *gin.Context) {
		setHostingCardsTestAuth(c, userIDs[1], service.RoleAdmin, service.AuditAuthMethodJWT)
	}, h.AdminGetUserHostingCards)

	read := func(path string) service.HostingCardsView {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.NotContains(t, rec.Body.String(), "evidence")
		var envelope struct {
			Data service.HostingCardsView `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		require.False(t, envelope.Data.AsOf.Before(now))
		require.Len(t, envelope.Data.Cards, 1)
		return envelope.Data
	}
	customer := read(fmt.Sprintf("/user/hosting/cards?user_id=%d", userIDs[1]))
	admin := read(fmt.Sprintf("/admin/users/%d/hosting/cards", userIDs[0]))
	require.Equal(t, customer.Cards, admin.Cards)
	card := customer.Cards[0]
	require.Equal(t, cardIDs[0], card.CardID)
	require.Equal(t, 1, card.Ordinal)
	require.True(t, card.EffectiveAt.Equal(effectiveAt))
	require.NotNil(t, card.ExpiresAt)
	require.True(t, card.ExpiresAt.Equal(expiresAt))
	require.True(t, card.Active)
	require.False(t, card.Expired)
	require.Nil(t, card.CumulativeUsedUSD)
	for _, window := range []service.HostingWindowView{card.FiveHour, card.SevenDay} {
		require.Equal(t, "active", window.Status)
		require.NotNil(t, window.StartsAt)
		require.NotNil(t, window.EndsAt)
		for _, asOf := range []time.Time{customer.AsOf, admin.AsOf} {
			require.False(t, asOf.Before(*window.StartsAt))
			require.True(t, asOf.Before(*window.EndsAt))
		}
		require.NotNil(t, window.UsedUSD)
		require.Equal(t, 0.0, *window.UsedUSD)
		require.NotNil(t, window.Ratio)
		require.Equal(t, 0.0, *window.Ratio)
	}
	require.True(t, card.FiveHour.StartsAt.Equal(fiveHourStart))
	require.True(t, card.SevenDay.StartsAt.Equal(effectiveAt))

	other := read(fmt.Sprintf("/other/user/hosting/cards?user_id=%d", userIDs[0])).Cards[0]
	require.Equal(t, cardIDs[1], other.CardID)
	require.Equal(t, service.HostingWindowView{Status: "not_started"}, other.FiveHour)
	require.Equal(t, service.HostingWindowView{Status: "pending"}, other.SevenDay)
}

func TestHostingCardsAdminHandlerRequiresAdminJWT(t *testing.T) {
	for _, tc := range []struct {
		name, role, method string
	}{
		{"customer JWT", "user", service.AuditAuthMethodJWT},
		{"admin API key", service.RoleAdmin, service.AuditAuthMethodAdminAPIKey},
		{"MCP", service.RoleAdmin, "mcp"},
		{"no auth method", service.RoleAdmin, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewSubscriptionHandler(nil)
			router := gin.New()
			router.GET("/admin/users/:id/hosting/cards", func(c *gin.Context) {
				setHostingCardsTestAuth(c, 1, tc.role, tc.method)
			}, h.AdminGetUserHostingCards)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/users/2/hosting/cards", nil))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
}

func setHostingCardsTestAuth(c *gin.Context, userID int64, role, method string) {
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID})
	c.Set(string(middleware.ContextKeyUserRole), role)
	c.Set("auth_method", method)
}
