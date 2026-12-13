package mcp

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemoryReplayStoreSingleUseAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	store := NewReplayStore()

	require.NoError(t, store.Consume("jti-1", now.Add(time.Minute), now))
	require.ErrorIs(t, store.Consume("jti-1", now.Add(time.Minute), now.Add(time.Second)), ErrCodeReplayed)
	// Expired entry for the same id is evicted on lookup without hitting capacity.
	require.NoError(t, store.Consume("jti-1", now.Add(2*time.Minute), now.Add(time.Minute)))
	require.ErrorIs(t, store.Consume("", now.Add(time.Minute), now), ErrCodeReplayed)
	require.ErrorIs(t, store.Consume("jti-expired", now, now), ErrCodeReplayed)
}

func TestMemoryReplayStoreCapacityAndPurge(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	store := NewReplayStore()

	for i := range MaxEntries {
		exp := now.Add(time.Minute)
		if i == 0 {
			exp = now.Add(10 * time.Second)
		}
		require.NoError(t, store.Consume(fmt.Sprintf("jti-%d", i), exp, now))
	}

	// All 4096 entries remain unexpired at now + 5s -> fail closed.
	err := store.Consume("overflow", now.Add(time.Minute), now.Add(5*time.Second))
	require.ErrorIs(t, err, ErrReplayCapacity)

	// At now + 10s, jti-0 has expired and is purged before inserting.
	require.NoError(t, store.Consume("after-purge", now.Add(2*time.Minute), now.Add(10*time.Second)))
}

func TestMemoryReplayStoreConcurrentSingleUse(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	store := NewReplayStore()

	const workers = 32
	var successes atomic.Int32
	var replayed atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)

	for range workers {
		go func() {
			defer wg.Done()
			err := store.Consume("shared-jti", now.Add(time.Minute), now)
			switch err {
			case nil:
				successes.Add(1)
			case ErrCodeReplayed:
				replayed.Add(1)
			}
		}()
	}

	wg.Wait()
	assert.Equal(t, int32(1), successes.Load())
	assert.Equal(t, int32(workers-1), replayed.Load())
}

func TestMemoryRefreshTrackerRotationReplayRevocationAndCapacity(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	tracker := NewRefreshTracker()
	exp := now.Add(time.Hour)

	require.NoError(t, tracker.Use("fam-1", 1, exp, now))
	require.NoError(t, tracker.Use("fam-1", 2, exp, now.Add(time.Minute)))

	// Replaying generation 1 revokes the entire family, blocking generation 3 too.
	require.ErrorIs(t, tracker.Use("fam-1", 1, exp, now.Add(2*time.Minute)), ErrRefreshTokenReplayed)
	require.ErrorIs(t, tracker.Use("fam-1", 3, exp, now.Add(3*time.Minute)), ErrRefreshTokenReplayed)

	// Empty family, invalid generation, or already-expired bounds fail closed.
	require.ErrorIs(t, tracker.Use("", 1, exp, now), ErrRefreshTokenReplayed)
	require.ErrorIs(t, tracker.Use("fam-2", 0, exp, now), ErrRefreshTokenReplayed)
	require.ErrorIs(t, tracker.Use("fam-2", 1, now, now), ErrRefreshTokenReplayed)

	bounded := NewRefreshTrackerWithLimit(1)
	require.NoError(t, bounded.Use("cap-1", 1, now.Add(10*time.Second), now))
	require.ErrorIs(t, bounded.Use("cap-2", 1, exp, now.Add(5*time.Second)), ErrReplayCapacity)
	// Expired family is purged so new family fits.
	require.NoError(t, bounded.Use("cap-2", 1, exp, now.Add(10*time.Second)))

	// Expired family is removed on lookup without requiring a capacity sweep.
	require.NoError(t, tracker.Use("fam-exp", 1, now.Add(10*time.Second), now))
	require.NoError(t, tracker.CheckReplay("fam-exp", 1, now.Add(10*time.Second)))
	require.NoError(t, tracker.Use("fam-exp", 1, exp, now.Add(10*time.Second)))

	// CheckReplay leaves unused generations unconsumed and revokes replayed generations.
	require.NoError(t, bounded.CheckReplay("cap-2", 2, now.Add(11*time.Second)))
	require.NoError(t, bounded.Use("cap-2", 2, exp, now.Add(12*time.Second)))
	require.ErrorIs(t, bounded.CheckReplay("cap-2", 1, now.Add(13*time.Second)), ErrRefreshTokenReplayed)
	require.ErrorIs(t, bounded.Use("cap-2", 3, exp, now.Add(14*time.Second)), ErrRefreshTokenReplayed)
}

func TestMemoryRefreshTrackerConcurrentSameGenerationRevokesFamily(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	tracker := NewRefreshTracker()
	exp := now.Add(time.Hour)

	const workers = 32
	var successes atomic.Int32
	var replayed atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)

	for range workers {
		go func() {
			defer wg.Done()
			switch tracker.Use("fam-concurrent", 1, exp, now) {
			case nil:
				successes.Add(1)
			case ErrRefreshTokenReplayed:
				replayed.Add(1)
			}
		}()
	}

	wg.Wait()
	assert.Equal(t, int32(1), successes.Load())
	assert.Equal(t, int32(workers-1), replayed.Load())
	require.ErrorIs(t, tracker.Use("fam-concurrent", 2, exp, now.Add(time.Second)), ErrRefreshTokenReplayed)
}
