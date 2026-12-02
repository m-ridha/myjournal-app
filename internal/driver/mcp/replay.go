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

// Consume purges expired entries first, rejects duplicates with ErrCodeReplayed,
// and fails closed with ErrReplayCapacity if still full.
func (s *MemoryReplayStore) Consume(id string, expiresAt time.Time, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for key, exp := range s.entries {
		if !exp.After(now) {
			delete(s.entries, key)
		}
	}

	if id == "" || !expiresAt.After(now) {
		return ErrCodeReplayed
	}
	if _, exists := s.entries[id]; exists {
		return ErrCodeReplayed
	}
	if len(s.entries) >= s.maxEntries {
		return ErrReplayCapacity
	}

	s.entries[id] = expiresAt
	return nil
}
