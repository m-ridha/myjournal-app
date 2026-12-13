package mcp

import (
	"errors"
	"sync"
	"time"
)

// MaxEntries bounds both the auth-code replay store and per-limiter maps.
const MaxEntries = 4096

var (
	// ErrReplayCapacity indicates the replay store cannot accept a new entry after purging expired ones.
	ErrReplayCapacity = errors.New("replay store at capacity")
	// ErrCodeReplayed indicates an authorization code identifier was already consumed or invalid.
	ErrCodeReplayed = errors.New("authorization code already consumed")
	// ErrRefreshTokenReplayed indicates a refresh token generation was already used or its family was revoked.
	ErrRefreshTokenReplayed = errors.New("refresh token replayed or revoked")
)

// MemoryReplayStore is a mutex-guarded bounded single-use authorization code store.
type MemoryReplayStore struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[string]time.Time
}

var _ ReplayStore = (*MemoryReplayStore)(nil)

// NewReplayStore constructs a bounded replay store using MaxEntries.
func NewReplayStore() *MemoryReplayStore {
	return NewReplayStoreWithLimit(MaxEntries)
}

// NewReplayStoreWithLimit constructs a bounded replay store with an explicit entry limit.
func NewReplayStoreWithLimit(maxEntries int) *MemoryReplayStore {
	if maxEntries < 1 {
		maxEntries = MaxEntries
	}
	return &MemoryReplayStore{
		maxEntries: maxEntries,
		entries:    make(map[string]time.Time),
	}
}

// Consume rejects duplicates with ErrCodeReplayed, purges expired entries only
// at capacity, and fails closed with ErrReplayCapacity if still full.
func (s *MemoryReplayStore) Consume(id string, expiresAt time.Time, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if id == "" || !expiresAt.After(now) {
		return ErrCodeReplayed
	}
	if existingExp, exists := s.entries[id]; exists {
		if existingExp.After(now) {
			return ErrCodeReplayed
		}
		delete(s.entries, id)
	}
	if len(s.entries) >= s.maxEntries {
		for key, exp := range s.entries {
			if !exp.After(now) {
				delete(s.entries, key)
			}
		}
		if len(s.entries) >= s.maxEntries {
			return ErrReplayCapacity
		}
	}

	s.entries[id] = expiresAt
	return nil
}

type refreshFamilyState struct {
	highestUsed int
	revoked     bool
	expiresAt   time.Time
}

// MemoryRefreshTracker tracks highest consumed refresh generation per token family and
// revokes the entire family upon replay detection within the current process.
type MemoryRefreshTracker struct {
	mu         sync.Mutex
	maxEntries int
	families   map[string]refreshFamilyState
}

var _ RefreshTracker = (*MemoryRefreshTracker)(nil)

// NewRefreshTracker constructs a bounded in-memory refresh token tracker using MaxEntries.
func NewRefreshTracker() *MemoryRefreshTracker {
	return NewRefreshTrackerWithLimit(MaxEntries)
}

// NewRefreshTrackerWithLimit constructs a bounded refresh token tracker with an explicit entry limit.
func NewRefreshTrackerWithLimit(maxEntries int) *MemoryRefreshTracker {
	if maxEntries < 1 {
		maxEntries = MaxEntries
	}
	return &MemoryRefreshTracker{
		maxEntries: maxEntries,
		families:   make(map[string]refreshFamilyState),
	}
}

// CheckReplay detects and revokes replayed or already-revoked refresh families without
// consuming an unused generation so transient provider outages do not burn valid tokens.
func (t *MemoryRefreshTracker) CheckReplay(familyID string, generation int, now time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if familyID == "" || generation < 1 {
		return ErrRefreshTokenReplayed
	}

	if existing, exists := t.families[familyID]; exists {
		if !existing.expiresAt.After(now) {
			delete(t.families, familyID)
			return nil
		}
		if existing.revoked || generation <= existing.highestUsed {
			existing.revoked = true
			t.families[familyID] = existing
			return ErrRefreshTokenReplayed
		}
	}

	return nil
}

// Use validates generation progression for familyID, revoking the family on replay and
// failing closed with ErrReplayCapacity when full after purging expired families.
func (t *MemoryRefreshTracker) Use(familyID string, generation int, expiresAt time.Time, now time.Time) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if familyID == "" || generation < 1 || !expiresAt.After(now) {
		return ErrRefreshTokenReplayed
	}

	if existing, exists := t.families[familyID]; exists {
		if !existing.expiresAt.After(now) {
			delete(t.families, familyID)
		} else {
			if existing.revoked || generation <= existing.highestUsed {
				existing.revoked = true
				t.families[familyID] = existing
				return ErrRefreshTokenReplayed
			}
			t.families[familyID] = refreshFamilyState{
				highestUsed: generation,
				expiresAt:   expiresAt,
			}
			return nil
		}
	}

	if len(t.families) >= t.maxEntries {
		purgeExpiredFamilies(t.families, now)
		if len(t.families) >= t.maxEntries {
			return ErrReplayCapacity
		}
	}

	t.families[familyID] = refreshFamilyState{
		highestUsed: generation,
		expiresAt:   expiresAt,
	}
	return nil
}

func purgeExpiredFamilies(families map[string]refreshFamilyState, now time.Time) {
	for key, entry := range families {
		if !entry.expiresAt.After(now) {
			delete(families, key)
		}
	}
}
