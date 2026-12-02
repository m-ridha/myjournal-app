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
