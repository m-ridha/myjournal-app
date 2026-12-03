package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/config"
	"myjournal-app/internal/testutil"
)

func TestUserLimiterBurstRefillAndIsolation(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	limiter := NewUserLimiter(clk)

	for range UserBurst {
		allowed, retryAfter := limiter.Allow("google", "user-1")
		require.True(t, allowed)
		assert.Equal(t, 0, retryAfter)
	}

	allowed, retryAfter := limiter.Allow("google", "user-1")
	assert.False(t, allowed)
	assert.Equal(t, 1, retryAfter)

	// Separate user account stays unaffected.
	allowed, retryAfter = limiter.Allow("google", "user-2")
	assert.True(t, allowed)
	assert.Equal(t, 0, retryAfter)

	// After 500ms at 2 req/s, 1 token has refilled.
	clk.Time = clk.Time.Add(500 * time.Millisecond)
	allowed, retryAfter = limiter.Allow("google", "user-1")
	assert.True(t, allowed)
	assert.Equal(t, 0, retryAfter)
}

func TestLimiterMapPurgesIdleBeforeEvictingOldest(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	m := NewLimiterMap(UserRate, 1, 2, IdleTTL, clk)

	allowed, _ := m.Allow("key-1")
	require.True(t, allowed)

	clk.Time = clk.Time.Add(100 * time.Millisecond)
	allowed, _ = m.Allow("key-2")
	require.True(t, allowed)

	// Before IdleTTL expires and before 1 token refills, inserting key-3 evicts oldest-idle key-1.
	clk.Time = clk.Time.Add(100 * time.Millisecond)
	allowed, _ = m.Allow("key-3")
	require.True(t, allowed)

	// key-2 stayed in map with an unrefilled 1-token bucket.
	allowed, _ = m.Allow("key-2")
	assert.False(t, allowed)

	// key-1 was evicted, so calling it allocates a fresh bucket with full burst (evicts key-3).
	allowed, _ = m.Allow("key-1")
	assert.True(t, allowed)

	// Make key-2 expired past IdleTTL while keeping key-1 fresh; inserting key-4 purges key-2, preserving key-1.
	clk.Time = clk.Time.Add(IdleTTL - time.Second)
	allowed, _ = m.Allow("key-1")
	require.True(t, allowed)

	clk.Time = clk.Time.Add(2 * time.Second)
	allowed, _ = m.Allow("key-4")
	require.True(t, allowed)
	assert.Len(t, m.entries, 2)
	_, hasKey1 := m.entries["key-1"]
	_, hasKey2 := m.entries["key-2"]
	assert.True(t, hasKey1)
	assert.False(t, hasKey2)
}

func TestLimiterMapEnforcesMaxEntries(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	m := NewLimiterMap(UserRate, UserBurst, MaxEntries, IdleTTL, clk)

	for i := range MaxEntries + 128 {
		clk.Time = clk.Time.Add(time.Millisecond)
		allowed, _ := m.Allow(fmt.Sprintf("user-%d", i))
		require.True(t, allowed)
	}

	assert.Len(t, m.entries, MaxEntries)
	assert.Equal(t, MaxEntries, m.order.Len())
}

func TestIPLimiterProxyIPSources(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}

	_, err := NewIPLimiter("invalid-source", clk)
	require.Error(t, err)

	tests := []struct {
		name       string
		source     string
		remoteAddr string
		headers    map[string][]string
		wantIP     string
	}{
		{
			name:       "none uses remote addr",
			source:     config.ProxyIPNone,
			remoteAddr: "203.0.113.10:54321",
			headers:    map[string][]string{"X-Forwarded-For": {"198.51.100.1"}},
			wantIP:     "203.0.113.10",
		},
		{
			name:       "empty defaults to remote addr",
			source:     "",
			remoteAddr: "[2001:db8::1]:8080",
			wantIP:     "2001:db8::1",
		},
		{
			name:       "rightmost xff selects rightmost valid IP",
			source:     config.ProxyIPRightmostXFF,
			remoteAddr: "10.0.0.1:443",
			headers:    map[string][]string{"X-Forwarded-For": {"198.51.100.1, 198.51.100.2", "203.0.113.42, garbage"}},
			wantIP:     "203.0.113.42",
		},
		{
			name:       "rightmost xff falls back to remote addr when missing",
			source:     config.ProxyIPRightmostXFF,
			remoteAddr: "198.51.100.77:1234",
			wantIP:     "198.51.100.77",
		},
		{
			name:       "CF-Connecting-IP header",
			source:     config.ProxyIPCFHeader,
			remoteAddr: "10.0.0.1:443",
			headers:    map[string][]string{"CF-Connecting-IP": {"192.0.2.55"}},
			wantIP:     "192.0.2.55",
		},
		{
			name:       "True-Client-IP header",
			source:     config.ProxyIPTrueClientIP,
			remoteAddr: "10.0.0.1:443",
			headers:    map[string][]string{"True-Client-IP": {"192.0.2.88"}},
			wantIP:     "192.0.2.88",
		},
		{
			name:       "X-Real-IP header",
			source:     config.ProxyIPXRealIP,
			remoteAddr: "10.0.0.1:443",
			headers:    map[string][]string{"X-Real-IP": {"192.0.2.99"}},
			wantIP:     "192.0.2.99",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limiter, err := NewIPLimiter(tt.source, clk)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/oauth/token", nil)
			req.RemoteAddr = tt.remoteAddr
			for key, vals := range tt.headers {
				for _, val := range vals {
					req.Header.Add(key, val)
				}
			}
			assert.Equal(t, tt.wantIP, limiter.ClientIP(req))
		})
	}
}

func TestIPLimiterGlobalFallbackAndRetryAfter(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	limiter, err := NewIPLimiter(config.ProxyIPNone, clk)
	require.NoError(t, err)

	// Single IP hits per-IP burst (10), then 11th returns 429 with rounded-up Retry-After (2s for 0.5 req/s).
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for range IPBurst {
		req := httptest.NewRequest(http.MethodPost, "/oauth/register", nil)
		req.RemoteAddr = "198.51.100.1:1000"
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		require.Equal(t, http.StatusOK, res.Code)
	}

	req := httptest.NewRequest(http.MethodPost, "/oauth/register", nil)
	req.RemoteAddr = "198.51.100.1:1001"
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	assert.Equal(t, http.StatusTooManyRequests, res.Code)
	assert.Equal(t, "2", res.Header().Get("Retry-After"))
	assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))

	// Distinct IPs under PROXY_IP_SOURCE=none still hit the global fallback cap (20 total).
	for i := range globalFallbackBurst - IPBurst {
		otherReq := httptest.NewRequest(http.MethodPost, "/oauth/register", nil)
		otherReq.RemoteAddr = fmt.Sprintf("198.51.100.%d:1000", i+2)
		otherRes := httptest.NewRecorder()
		handler.ServeHTTP(otherRes, otherReq)
		require.Equal(t, http.StatusOK, otherRes.Code)
	}

	overflowReq := httptest.NewRequest(http.MethodPost, "/oauth/register", nil)
	overflowReq.RemoteAddr = "198.51.100.250:1000"
	overflowRes := httptest.NewRecorder()
	handler.ServeHTTP(overflowRes, overflowReq)
	assert.Equal(t, http.StatusTooManyRequests, overflowRes.Code)
	assert.NotEmpty(t, overflowRes.Header().Get("Retry-After"))
}
