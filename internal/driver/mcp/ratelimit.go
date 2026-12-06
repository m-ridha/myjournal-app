package mcp

import (
	"container/list"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"myjournal-app/internal/core/journal"
)

const (
	// IdleTTL is the inactivity window after which limiter entries expire.
	IdleTTL = 15 * time.Minute

	// UserRate and UserBurst bound per-user MCP calls on /mcp.
	UserRate  = rate.Limit(2)
	UserBurst = 12

	// IPRate and IPBurst bound pre-auth OAuth requests per caller IP on /oauth/*.
	IPRate  = rate.Limit(0.5)
	IPBurst = 10

	globalFallbackRate  = rate.Limit(2)
	globalFallbackBurst = 20

	proxySourceNone        = "none"
	proxySourceRightmost   = "rightmost-xff"
	proxySourceHeaderCF    = "header:CF-Connecting-IP"
	proxySourceHeaderTrue  = "header:True-Client-IP"
	proxySourceHeaderXReal = "header:X-Real-IP"
)

type limiterEntry struct {
	key      string
	limiter  *rate.Limiter
	lastSeen time.Time
}

// LimiterMap is a mutex-guarded bounded map of token-bucket limiters that
// purges expired idle entries and evicts the oldest-idle entry at capacity.
type LimiterMap struct {
	mu         sync.Mutex
	rate       rate.Limit
	burst      int
	maxEntries int
	idleTTL    time.Duration
	now        func() time.Time
	entries    map[string]*list.Element
	order      *list.List
}

// NewLimiterMap constructs a bounded evicting rate limiter map using the supplied clock.
func NewLimiterMap(limit rate.Limit, burst, maxEntries int, idleTTL time.Duration, clk journal.Clock) *LimiterMap {
	if maxEntries < 1 {
		maxEntries = MaxEntries
	}
	if idleTTL <= 0 {
		idleTTL = IdleTTL
	}
	now := time.Now
	if clk != nil {
		now = clk.Now
	}
	return &LimiterMap{
		rate:       limit,
		burst:      burst,
		maxEntries: maxEntries,
		idleTTL:    idleTTL,
		now:        now,
		entries:    make(map[string]*list.Element),
		order:      list.New(),
	}
}

// Allow consumes one token for key if available, or returns false with a rounded-up
// Retry-After duration in whole seconds.
func (m *LimiterMap) Allow(key string) (bool, int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	lim := m.getOrCreateLocked(key, now)

	reservation := lim.ReserveN(now, 1)
	if !reservation.OK() {
		return false, 1
	}
	delay := reservation.DelayFrom(now)
	if delay <= 0 {
		return true, 0
	}
	reservation.CancelAt(now)

	seconds := int(math.Ceil(delay.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return false, seconds
}

func (m *LimiterMap) getOrCreateLocked(key string, now time.Time) *rate.Limiter {
	m.purgeExpiredLocked(now)

	if elem, ok := m.entries[key]; ok {
		entry := elem.Value.(*limiterEntry)
		entry.lastSeen = now
		m.order.MoveToBack(elem)
		return entry.limiter
	}

	if len(m.entries) >= m.maxEntries {
		m.evictOldestLocked()
	}

	entry := &limiterEntry{
		key:      key,
		limiter:  rate.NewLimiter(m.rate, m.burst),
		lastSeen: now,
	}
	elem := m.order.PushBack(entry)
	m.entries[key] = elem
	return entry.limiter
}

func (m *LimiterMap) purgeExpiredLocked(now time.Time) {
	for elem := m.order.Front(); elem != nil; {
		next := elem.Next()
		entry := elem.Value.(*limiterEntry)
		if now.Sub(entry.lastSeen) < m.idleTTL {
			elem = next
			continue
		}
		m.order.Remove(elem)
		delete(m.entries, entry.key)
		elem = next
	}
}

func (m *LimiterMap) evictOldestLocked() {
	front := m.order.Front()
	if front == nil {
		return
	}
	oldest := front.Value.(*limiterEntry)
	for elem := front.Next(); elem != nil; elem = elem.Next() {
		candidate := elem.Value.(*limiterEntry)
		if candidate.lastSeen.Before(oldest.lastSeen) {
			front = elem
			oldest = candidate
		}
	}
	m.order.Remove(front)
	delete(m.entries, oldest.key)
}

// UserLimiter enforces per-user token bucket limits on /mcp.
type UserLimiter struct {
	buckets *LimiterMap
}

// NewUserLimiter constructs the bounded per-user limiter for /mcp requests.
func NewUserLimiter(clk journal.Clock) *UserLimiter {
	return &UserLimiter{
		buckets: NewLimiterMap(UserRate, UserBurst, MaxEntries, IdleTTL, clk),
	}
}

// Allow checks the rate limit for the authenticated provider/account pair.
func (l *UserLimiter) Allow(providerID, accountID string) (bool, int) {
	return l.buckets.Allow(providerID + ":" + accountID)
}

// IPLimiter enforces bounded pre-auth IP rate limiting on /oauth/* routes.
type IPLimiter struct {
	proxyIPSource string
	headerName    string
	buckets       *LimiterMap
	globalMu      sync.Mutex
	global        *rate.Limiter
	now           func() time.Time
}

// NewIPLimiter constructs an IP rate limiter honoring the startup PROXY_IP_SOURCE setting.
func NewIPLimiter(proxyIPSource string, clk journal.Clock) (*IPLimiter, error) {
	now := time.Now
	if clk != nil {
		now = clk.Now
	}

	limiter := &IPLimiter{
		proxyIPSource: proxyIPSource,
		buckets:       NewLimiterMap(IPRate, IPBurst, MaxEntries, IdleTTL, clk),
		now:           now,
	}

	switch proxyIPSource {
	case "", proxySourceNone:
		limiter.proxyIPSource = proxySourceNone
		limiter.global = rate.NewLimiter(globalFallbackRate, globalFallbackBurst)
	case proxySourceRightmost:
	case proxySourceHeaderCF:
		limiter.headerName = "CF-Connecting-IP"
	case proxySourceHeaderTrue:
		limiter.headerName = "True-Client-IP"
	case proxySourceHeaderXReal:
		limiter.headerName = "X-Real-IP"
	default:
		return nil, fmt.Errorf("unsupported PROXY_IP_SOURCE %q", proxyIPSource)
	}

	return limiter, nil
}

// ClientIP resolves the caller IP address according to PROXY_IP_SOURCE.
func (l *IPLimiter) ClientIP(r *http.Request) string {
	switch l.proxyIPSource {
	case proxySourceRightmost:
		if ip := rightmostXFFIP(r.Header.Values("X-Forwarded-For")); ip != "" {
			return ip
		}
	case proxySourceHeaderCF, proxySourceHeaderTrue, proxySourceHeaderXReal:
		if ip := parseIPString(r.Header.Get(l.headerName)); ip != "" {
			return ip
		}
	}

	if ip := remoteAddrIP(r.RemoteAddr); ip != "" {
		return ip
	}
	return "unknown"
}

// AllowRequest checks the pre-auth IP bucket (and global fallback bucket when PROXY_IP_SOURCE=none).
func (l *IPLimiter) AllowRequest(r *http.Request) (bool, int) {
	allowed, retryAfter := l.buckets.Allow(l.ClientIP(r))
	if !allowed {
		return false, retryAfter
	}
	if l.global != nil {
		return l.allowGlobal()
	}
	return true, 0
}

func (l *IPLimiter) allowGlobal() (bool, int) {
	l.globalMu.Lock()
	defer l.globalMu.Unlock()

	now := l.now()
	reservation := l.global.ReserveN(now, 1)
	if !reservation.OK() {
		return false, 1
	}
	delay := reservation.DelayFrom(now)
	if delay <= 0 {
		return true, 0
	}
	reservation.CancelAt(now)

	seconds := int(math.Ceil(delay.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return false, seconds
}

// Middleware enforces the pre-auth IP rate limit and returns HTTP 429 with Retry-After when exceeded.
func (l *IPLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, retryAfter := l.AllowRequest(r)
		if !allowed {
			writeRateLimited(w, retryAfter, errCodeTemporarilyUnavailable, errDescRateLimitExceeded)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeRateLimited(w http.ResponseWriter, retryAfter int, code, description string) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(oauthErrorResponse{
		Error:            code,
		ErrorDescription: description,
	})
}

func rightmostXFFIP(values []string) string {
	for i := len(values) - 1; i >= 0; i-- {
		parts := strings.Split(values[i], ",")
		for j := len(parts) - 1; j >= 0; j-- {
			if ip := parseIPString(parts[j]); ip != "" {
				return ip
			}
		}
	}
	return ""
}

func remoteAddrIP(remoteAddr string) string {
	host := strings.TrimSpace(remoteAddr)
	if host == "" {
		return ""
	}
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	return parseIPString(host)
}

func parseIPString(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return addr.Unmap().String()
}
