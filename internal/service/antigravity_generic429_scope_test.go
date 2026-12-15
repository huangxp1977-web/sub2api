//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

const scopeHydrogen = "gemini-3.5-hydrogen-high"
const scopeFlash = "gemini-3-flash"
const scopeGeneric429 = `{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED"}}`

// A persistent fake repository: reads return fresh snapshots, not the request's
// mutated account. This catches persistent writes as well as local prechecks.
type scope429Repo struct {
	AccountRepository
	records map[int64]map[string]time.Time
	calls   []modelRateLimitCall
}

func (r *scope429Repo) SetModelRateLimit(_ context.Context, id int64, key string, until time.Time, _ ...string) error {
	if r.records[id] == nil {
		r.records[id] = map[string]time.Time{}
	}
	r.records[id][key] = until
	r.calls = append(r.calls, modelRateLimitCall{accountID: id, modelKey: key, resetAt: until})
	return nil
}
func (r *scope429Repo) snapshot(id int64, plan string) *Account {
	a := &Account{ID: id, Name: fmt.Sprint(id), Platform: PlatformAntigravity, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Credentials: map[string]any{"plan_type": plan, "model_mapping": map[string]any{scopeHydrogen: scopeHydrogen, "gemini-3.5-hydrogen-low": "gemini-3.5-hydrogen-low", scopeFlash: scopeFlash, "gemini-4-argon-high": "gemini-4-argon-high", "gemini-3.1-flash-image": "gemini-3.1-flash-image", "claude-sonnet-4-5": "claude-sonnet-4-5"}}}
	for key, until := range r.records[id] {
		setAccountModelRateLimitSnapshot(a, key, until, "", time.Now())
	}
	return a
}

type scope429HTTP struct {
	status int
	body   string
	ids    []int64
}

func (u *scope429HTTP) Do(_ *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	u.ids = append(u.ids, id)
	return &http.Response{StatusCode: u.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(u.body))}, nil
}
func (u *scope429HTTP) DoWithTLS(r *http.Request, p string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(r, p, id, n)
}
func scope429Forward(s *AntigravityGatewayService, a *Account, model string, u HTTPUpstream) (*antigravityRetryLoopResult, error) {
	return s.antigravityRetryLoop(antigravityRetryLoopParams{prefix: "[scope429]", ctx: context.Background(), account: a, accessToken: "fake-not-a-credential", action: "generateContent", body: []byte(`{"request":{"contents":[{"role":"user","parts":[{"text":"offline fixture"}]}]}}`), httpUpstream: u, requestedModel: model, handleError: s.handleUpstreamError})
}
func TestGeneric429FullRetryScope(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "https://fake.invalid")
	t.Setenv(antigravityFallbackSecondsEnv, "60")
	synctest.Test(t, func(t *testing.T) {
		repo := &scope429Repo{records: map[int64]map[string]time.Time{}}
		svc := &AntigravityGatewayService{accountRepo: repo}
		bad := &scope429HTTP{status: 429, body: scopeGeneric429}
		r, err := scope429Forward(svc, repo.snapshot(42, "Pro"), scopeHydrogen, bad)
		require.NoError(t, err)
		require.Equal(t, 429, r.resp.StatusCode)
		r.resp.Body.Close()
		require.Len(t, bad.ids, 3, "ordinary 429 retains exactly the original three supplier attempts")
		require.Len(t, repo.calls, 1, "generic Hydrogen rejection must not persist a Gemini family cooldown")
		require.Equal(t, scopeHydrogen, repo.calls[0].modelKey)
		a := repo.snapshot(42, "Pro")
		require.False(t, a.IsSchedulableForModel(scopeHydrogen))
		require.True(t, a.IsSchedulableForModel(scopeFlash))
		good := &scope429HTTP{status: 200, body: "ok"}
		_, err = scope429Forward(svc, a, scopeHydrogen, good)
		require.Error(t, err)
		require.Empty(t, good.ids, "cooled exact model must not dispatch")
		r, err = scope429Forward(svc, a, scopeFlash, good)
		require.NoError(t, err)
		require.Equal(t, 200, r.resp.StatusCode)
		r.resp.Body.Close()
		require.Len(t, good.ids, 1)
		// The retry loop exposes the switch; emulate the handler's next-account
		// selection without claiming this is a complete HTTP-handler integration.
		b := repo.snapshot(18, "Pro")
		require.True(t, b.IsSchedulableForModel(scopeHydrogen))
		r, err = scope429Forward(svc, b, scopeHydrogen, good)
		require.NoError(t, err)
		r.resp.Body.Close()
		require.Equal(t, []int64{42, 18}, good.ids)
		require.Empty(t, repo.records[18])
		// Same exact model only: a distinct Hydrogen variant is not newly grouped.
		require.True(t, a.IsSchedulableForModel("gemini-3.5-hydrogen-low"))
		time.Sleep(61 * time.Second) // virtual clock, no production timing/config change
		a = repo.snapshot(42, "Pro")
		require.True(t, a.IsSchedulableForModel(scopeHydrogen))
		r, err = scope429Forward(svc, a, scopeHydrogen, good)
		require.NoError(t, err)
		r.resp.Body.Close()
		require.Equal(t, []int64{42, 18, 42}, good.ids)
	})
}
func TestGeneric429LegacySharedRead(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "https://fake.invalid")
	synctest.Test(t, func(t *testing.T) {
		repo := &scope429Repo{records: map[int64]map[string]time.Time{42: {antigravityGeminiModelRateLimitKey: time.Now().Add(time.Minute)}}}
		svc := &AntigravityGatewayService{accountRepo: repo}
		u := &scope429HTTP{status: 200, body: "ok"}
		for _, m := range []string{scopeHydrogen, scopeFlash} {
			a := repo.snapshot(42, "Pro")
			require.False(t, a.IsSchedulableForModel(m))
			_, err := scope429Forward(svc, a, m, u)
			require.Error(t, err)
		}
		require.Empty(t, u.ids)
		require.Empty(t, repo.calls, "legacy shared state must not be cleared or rewritten")
	})
}
func TestGeneric429SmartSharedPreserved(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "https://fake.invalid")
	synctest.Test(t, func(t *testing.T) {
		repo := &scope429Repo{records: map[int64]map[string]time.Time{}}
		svc := &AntigravityGatewayService{accountRepo: repo}
		body := fmt.Sprintf(`{"error":{"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{"model":%q}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"60s"}]}}`, scopeHydrogen)
		u := &scope429HTTP{status: 429, body: body}
		_, err := scope429Forward(svc, repo.snapshot(42, "Pro"), scopeHydrogen, u)
		require.Error(t, err)
		require.Len(t, u.ids, 1)
		require.Contains(t, repo.records[42], antigravityGeminiModelRateLimitKey)
		a := repo.snapshot(42, "Pro")
		require.False(t, a.IsSchedulableForModel(scopeFlash))
		require.True(t, repo.snapshot(18, "Pro").IsSchedulableForModel(scopeFlash))
	})
}
func TestGeneric429SpecialScopes(t *testing.T) {
	t.Setenv(antigravityForwardBaseURLEnv, "https://fake.invalid")
	t.Setenv(antigravityFallbackSecondsEnv, "60")
	for _, tc := range []struct{ model, plan string }{
		{"gemini-4-argon-high", "Pro"}, {"gemini-3.1-flash-image", "Pro"}, {"claude-sonnet-4-5", "Pro"}, {scopeHydrogen, "Ultra"},
	} {
		t.Run(tc.model+tc.plan, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repo := &scope429Repo{records: map[int64]map[string]time.Time{}}
				svc := &AntigravityGatewayService{accountRepo: repo}
				u := &scope429HTTP{status: 429, body: scopeGeneric429}
				r, err := scope429Forward(svc, repo.snapshot(42, tc.plan), tc.model, u)
				require.NoError(t, err)
				require.Equal(t, 429, r.resp.StatusCode)
				r.resp.Body.Close()
				require.Len(t, u.ids, 3)
				// Pro Argon generic errors keep the separate family; other generic errors
				// are exact-only, including image and native Claude exclusions.
				keys := []string{resolveFinalAntigravityModelKey(context.Background(), repo.snapshot(42, tc.plan), tc.model)}
				if tc.model == "gemini-4-argon-high" {
					keys = append(keys, antigravityArgonModelRateLimitKey)
				}
				got := []string{}
				for _, c := range repo.calls {
					got = append(got, c.modelKey)
				}
				require.ElementsMatch(t, keys, got)
				require.True(t, repo.snapshot(42, tc.plan).IsSchedulableForModel(scopeFlash))
			})
		})
	}
}
