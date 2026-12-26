//go:build unit

package routes

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type svgContractPort struct {
	t                   *testing.T
	ordinaryBodies      []string
	specialtyBodies     []string
	specialtyAccountIDs []int64
	specialtyStream     bool
	specialtyText       string
	specialtyStopReason string
}

func (p *svgContractPort) Do(r *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	wire, err := io.ReadAll(r.Body)
	require.NoError(p.t, err)
	require.NoError(p.t, r.Body.Close())

	if service.HTTPUpstreamRedirectsDisabled(r.Context()) {
		p.specialtyBodies = append(p.specialtyBodies, string(wire))
		p.specialtyAccountIDs = append(p.specialtyAccountIDs, id)
		stopReason := p.specialtyStopReason
		if stopReason == "" {
			stopReason = "end_turn"
		}
		if p.specialtyStream {
			encodedText, err := json.Marshal(p.specialtyText)
			require.NoError(p.t, err)
			sse := fmt.Sprintf(
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_svg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":%q,\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n"+
					"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%s}}\n\n"+
					"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":%q,\"stop_sequence\":null},\"usage\":{\"output_tokens\":7}}\n\n"+
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
				reasoningSystemModel, string(encodedText), stopReason,
			)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "request-id": {"req_svg_stream_1"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}, nil
		}
		payload, err := json.Marshal(map[string]any{
			"id":            "msg_svg_json_1",
			"type":          "message",
			"role":          "assistant",
			"model":         reasoningSystemModel,
			"content":       []map[string]any{{"type": "text", "text": p.specialtyText}},
			"stop_reason":   stopReason,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 5, "output_tokens": 7},
		})
		require.NoError(p.t, err)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}, "request-id": {"req_svg_json_1"}},
			Body:       io.NopCloser(strings.NewReader(string(payload))),
		}, nil
	}

	p.ordinaryBodies = append(p.ordinaryBodies, string(wire))
	sse := fmt.Sprintf(
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ord_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":%q,\"content\":[],\"usage\":{\"input_tokens\":2,\"output_tokens\":0}}}\n\n"+
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ordinary reply\"}}\n\n"+
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n"+
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		reasoningSystemModel,
	)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}, "request-id": {"req_ord_1"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}, nil
}

func (p *svgContractPort) DoWithTLS(r *http.Request, proxy string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return p.Do(r, proxy, id, n)
}

func TestSVGArtifactContractHTTP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const validSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`

	for _, tc := range []struct {
		name               string
		prompt             string
		stream             bool
		upstreamText       string
		upstreamStopReason string
		wantStatus         int
		wantRoute          string
		wantSpecialtyCalls int
		wantOrdinaryCalls  int
		wantUsageLogs      int
		wantErrCode        string
	}{
		{
			name:               "svg_not_png_routes_to_svg_specialty",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             true,
			upstreamText:       validSVG,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusOK,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      1,
		},
		{
			name:               "png_only_stays_ordinary",
			prompt:             "只生成 PNG",
			stream:             true,
			wantStatus:         http.StatusOK,
			wantRoute:          "ordinary",
			wantSpecialtyCalls: 0,
			wantOrdinaryCalls:  1,
			wantUsageLogs:      1,
		},
		{
			name:               "svg_and_png_stays_ordinary",
			prompt:             "生成 SVG 图标并导出 PNG",
			stream:             true,
			wantStatus:         http.StatusOK,
			wantRoute:          "ordinary",
			wantSpecialtyCalls: 0,
			wantOrdinaryCalls:  1,
			wantUsageLogs:      1,
		},
		{
			name:               "stream_truncated_svg_rejected_without_handback",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             true,
			upstreamText:       `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12"`,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusBadGateway,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      0,
			wantErrCode:        "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE",
		},
		{
			name:               "stream_max_tokens_stop_reason_rejected_without_handback",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             true,
			upstreamText:       validSVG,
			upstreamStopReason: "max_tokens",
			wantStatus:         http.StatusBadGateway,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      0,
			wantErrCode:        "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE",
		},
		{
			name:               "stream_malformed_xml_rejected_without_handback",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             true,
			upstreamText:       `<svg viewBox="0 0 24 24"><circle cx="12"></rect></svg>`,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusBadGateway,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      0,
			wantErrCode:        "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE",
		},
		{
			name:               "stream_noncompliant_script_rejected_without_handback",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             true,
			upstreamText:       `<svg viewBox="0 0 24 24"><script>alert(1)</script><circle cx="12" cy="12" r="10"/></svg>`,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusBadGateway,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      0,
			wantErrCode:        "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE",
		},
		{
			name:               "stream_noncompliant_external_href_rejected_without_handback",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             true,
			upstreamText:       `<svg viewBox="0 0 24 24"><image href="https://evil.example/a.png"/></svg>`,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusBadGateway,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      0,
			wantErrCode:        "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE",
		},
		{
			name:               "nonstream_valid_complete_svg",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             false,
			upstreamText:       validSVG,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusOK,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      1,
		},
		{
			name:               "nonstream_malformed_svg_rejected_without_handback",
			prompt:             "生成 SVG 图标，不要 PNG",
			stream:             false,
			upstreamText:       `<svg viewBox="0 0 24 24"><circle cx="12"></rect></svg>`,
			upstreamStopReason: "end_turn",
			wantStatus:         http.StatusBadGateway,
			wantRoute:          "svg",
			wantSpecialtyCalls: 1,
			wantOrdinaryCalls:  0,
			wantUsageLogs:      0,
			wantErrCode:        "CLAUDE_SUPPLY_RESPONSE_UNAVAILABLE",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxBodySize: 1 << 20, TextMaxBodySize: 1 << 20}}
			cfg.JWT.Secret = "synthetic-svg-contract-binding"
			now := time.Now()
			group := &service.Group{ID: 3, Status: service.StatusActive, Platform: service.PlatformAnthropic, SubscriptionType: service.SubscriptionTypeSubscription, Hydrated: true, RateMultiplier: 1}
			user := &service.User{ID: 2, Status: service.StatusActive, Concurrency: 1, RPMLimit: 5}
			key := &service.APIKey{ID: 1, Key: "synthetic-svg-key", Status: service.StatusAPIKeyActive, UserID: user.ID, User: user, GroupID: &group.ID, Group: group}
			sub := &service.UserSubscription{ID: 4, UserID: user.ID, GroupID: group.ID, Status: service.SubscriptionStatusActive, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
			groupRepo, subRepo := firstReleaseGroups{group: group}, firstReleaseSubs{sub: sub}
			subs := service.NewSubscriptionService(groupRepo, subRepo, nil, nil, cfg)
			t.Cleanup(subs.Stop)
			rpm := &firstReleaseRPM{}
			billing := service.NewBillingCacheService(firstReleaseNoWallet{}, nil, subRepo, nil, rpm, nil, cfg, nil)
			t.Cleanup(billing.Stop)

			ordinary := service.Account{ID: 7, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-ordinary"}, Extra: map[string]any{"anthropic_passthrough": true}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, AccountGroups: []service.AccountGroup{{GroupID: group.ID}}}
			native := &service.Account{ID: 5, Type: service.AccountTypeAPIKey, Platform: service.PlatformAnthropic, Credentials: map[string]any{"api_key": "synthetic-native", "model_mapping": map[string]any{reasoningSystemModel: reasoningSystemModel}}, Status: service.StatusActive, Schedulable: true, Concurrency: 1, CreatedAt: now}
			accounts := &reasoningSystemAccounts{firstReleaseAccounts: firstReleaseAccounts{account: ordinary}, native: native}
			settingsRepo := reasoningSystemSettings{firstReleaseSettings: firstReleaseSettings{record: reasoningSystemAdmission(t, native, cfg.JWT.Secret, "https://api.anthropic.com", "", "synthetic-native")}}
			keys := service.NewAPIKeyService(firstReleaseKeys{key: key}, nil, nil, nil, nil, nil, cfg)
			settings := service.NewSettingService(settingsRepo, cfg)
			conc := service.NewConcurrencyService(firstReleaseSlots{})
			usage := &firstReleaseUsage{}
			port := &svgContractPort{
				t:                   t,
				specialtyStream:     tc.stream,
				specialtyText:       tc.upstreamText,
				specialtyStopReason: tc.upstreamStopReason,
			}

			gw := service.NewGatewayService(accounts, groupRepo, usage, usage, nil, subRepo, nil, nil, cfg, nil, conc, service.NewBillingService(cfg, nil), service.NewRateLimitService(accounts, usage, cfg, nil, nil), billing, nil, port, &service.DeferredService{}, nil, nil, nil, nil, settings, nil, nil, nil, nil, nil, nil)
			h := handler.NewGatewayHandler(gw, nil, nil, nil, nil, conc, billing, nil, keys, nil, nil, nil, nil, cfg, settings)
			router := gin.New()
			core, entries := observer.New(zap.InfoLevel)
			router.Use(middleware.ClientRequestID(), func(c *gin.Context) {
				c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), zap.New(core).With(zap.String("request_id", "fixture-svg-req-id"))))
				c.Next()
			})
			RegisterGatewayRoutes(router, &handler.Handlers{Gateway: h, OpenAIGateway: &handler.OpenAIGatewayHandler{}, AsyncImage: handler.NewAsyncImageHandler(nil, nil)}, middleware.NewAPIKeyAuthMiddleware(keys, subs, cfg), keys, subs, nil, settings, nil, cfg)

			reqBody, err := json.Marshal(map[string]any{
				"model":      reasoningSystemModel,
				"max_tokens": 1024,
				"stream":     tc.stream,
				"messages":   []map[string]any{{"role": "user", "content": tc.prompt}},
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(reqBody)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", key.Key)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			require.Len(t, port.specialtyBodies, tc.wantSpecialtyCalls)
			require.Len(t, port.ordinaryBodies, tc.wantOrdinaryCalls)
			require.Len(t, usage.logs, tc.wantUsageLogs)
			require.Len(t, usage.commands, tc.wantUsageLogs)

			logs := entries.FilterMessage("gateway.claude_route_decision").All()
			require.Len(t, logs, 1)
			require.Equal(t, tc.wantRoute, logs[0].ContextMap()["route"])

			if tc.wantErrCode != "" {
				require.Contains(t, w.Body.String(), tc.wantErrCode)
				require.NotContains(t, w.Body.String(), "event: message_stop")
				require.NotContains(t, w.Body.String(), "<script>")
				require.NotContains(t, w.Body.String(), "evil.example")
				return
			}
			require.Equal(t, &sub.ID, usage.commands[0].SubscriptionID)
			require.Zero(t, usage.commands[0].BalanceCost)
			require.Equal(t, &sub.ID, usage.logs[0].SubscriptionID)
			if tc.wantRoute == "svg" {
				require.Equal(t, native.ID, usage.logs[0].AccountID)
				if tc.stream {
					require.Contains(t, w.Body.String(), `http://www.w3.org/2000/svg`)
					require.Contains(t, w.Body.String(), `circle cx=\"12\"`)
					require.Equal(t, 1, strings.Count(w.Body.String(), "event: message_stop"))
				} else {
					var msg struct {
						Content    []struct{ Text string `json:"text"` } `json:"content"`
						StopReason string                                `json:"stop_reason"`
					}
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &msg))
					require.Len(t, msg.Content, 1)
					require.Equal(t, validSVG, msg.Content[0].Text)
					require.Equal(t, "end_turn", msg.StopReason)
				}
			} else {
				require.Equal(t, ordinary.ID, usage.logs[0].AccountID)
				require.Contains(t, w.Body.String(), "ordinary reply")
			}
		})
	}
}
