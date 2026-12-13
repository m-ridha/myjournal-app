package local

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"cloud.google.com/go/civil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	provider "myjournal-app/internal/core/connection"
	"myjournal-app/internal/core/journal"
)

func TestConcurrentStoresRejectStaleSave(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	initial, err := NewStore(root).Put(ctx, date, "original", "")
	require.NoError(t, err)
	assertConcurrentStaleConflict(t, 12, func(i int) journal.Store {
		if i%2 == 1 {
			return NewStore(filepath.Join(root, ".", "entries", ".."))
		}
		return NewStore(root)
	}, date, initial.Version)
}

func TestConcurrentProviderStoresRejectStaleSave(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	p := New("", root)
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	initialStore, err := p.Store(ctx, provider.Connection{})
	require.NoError(t, err)
	initial, err := initialStore.Put(ctx, date, "original", "")
	require.NoError(t, err)
	assertConcurrentStaleConflict(t, 12, func(int) journal.Store {
		store, storeErr := p.Store(ctx, provider.Connection{})
		if storeErr != nil {
			return nil
		}
		return store
	}, date, initial.Version)
}

func TestConcurrentSeparateProvidersRejectStaleSave(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	initialStore, err := New("", root).Store(ctx, provider.Connection{})
	require.NoError(t, err)
	initial, err := initialStore.Put(ctx, date, "original", "")
	require.NoError(t, err)
	assertConcurrentStaleConflict(t, 12, func(int) journal.Store {
		store, storeErr := New("", root).Store(ctx, provider.Connection{})
		if storeErr != nil {
			return nil
		}
		return store
	}, date, initial.Version)
}

func TestConcurrentSymlinkedRootRejectsStaleSave(t *testing.T) {
	t.Run("existing_root", func(t *testing.T) {
		realRoot := t.TempDir()
		linkRoot := filepath.Join(t.TempDir(), "link-root")
		require.NoError(t, os.Symlink(realRoot, linkRoot))

		ctx := context.Background()
		date := civil.Date{Year: 2026, Month: 10, Day: 9}
		initial, err := NewStore(realRoot).Put(ctx, date, "original", "")
		require.NoError(t, err)

		assertConcurrentStaleConflict(t, 12, func(i int) journal.Store {
			if i%2 == 1 {
				return NewStore(linkRoot)
			}
			return NewStore(realRoot)
		}, date, initial.Version)
	})

	t.Run("uncreated_leaf_under_symlinked_ancestor", func(t *testing.T) {
		realBase := t.TempDir()
		linkBase := filepath.Join(t.TempDir(), "link-base")
		require.NoError(t, os.Symlink(realBase, linkBase))

		realLeaf := filepath.Join(realBase, "nested", "leaf")
		linkLeaf := filepath.Join(linkBase, "nested", "leaf")
		assert.Equal(t, canonicalRoot(realLeaf), canonicalRoot(linkLeaf))

		date := civil.Date{Year: 2026, Month: 10, Day: 9}
		assertConcurrentStaleConflict(t, 12, func(i int) journal.Store {
			if i%2 == 1 {
				return NewStore(linkLeaf)
			}
			return NewStore(realLeaf)
		}, date, "")
	})
}

func TestDistinctRootsDoNotBlockEachOther(t *testing.T) {
	ctx := context.Background()
	storeA := NewStore(t.TempDir())
	storeB := NewStore(t.TempDir())
	unlockA, err := storeA.lockMutation(ctx)
	require.NoError(t, err)
	defer unlockA()

	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	saved, err := storeB.Put(ctx, date, "independent", "")
	require.NoError(t, err)
	assert.Equal(t, "independent", saved.Text)
}

func assertConcurrentStaleConflict(t *testing.T, workersCount int, newWorkerStore func(int) journal.Store, date civil.Date, base journal.Version) {
	t.Helper()
	ctx := context.Background()
	start := make(chan struct{})
	results := make(chan error, workersCount)
	var workers sync.WaitGroup
	for i := range workersCount {
		workers.Go(func() {
			store := newWorkerStore(i)
			if store == nil {
				results <- errors.New("nil store")
				return
			}
			<-start
			_, err := store.Put(ctx, date, "replacement", base)
			results <- err
		})
	}
	close(start)
	workers.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, journal.ErrConflict):
			conflicts++
		default:
			require.NoError(t, err)
		}
	}
	assert.Equal(t, 1, successes)
	assert.Equal(t, workersCount-1, conflicts)
}

func TestAtomicReplacementPreservesOpenReaders(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	ctx := context.Background()
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	original, err := store.Put(ctx, date, "original", "")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(filepath.Join(root, journal.EntryPath(date)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if _, err := store.Put(ctx, date, "replacement", original.Version); err != nil {
		t.Fatal(err)
	}
	old, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(old) != "original" {
		t.Fatalf("open reader saw %q", old)
	}
	current, err := store.Get(ctx, date)
	if err != nil || current.Text != "replacement" {
		t.Fatalf("current=%+v error=%v", current, err)
	}
}

func TestAtomicReplacementFailureKeepsOriginal(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "entry.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("rename failed")
	err := writeAtomically(context.Background(), path, []byte("replacement"), func(string, string) error { return failure })
	if !errors.Is(err, failure) {
		t.Fatalf("error=%v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatalf("data=%q error=%v", data, err)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 {
		t.Fatalf("staged files remain: %v error=%v", files, err)
	}
}

func TestRepeatedTrashPreservesEveryCopy(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	ctx := context.Background()
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	trashDir := filepath.Join(root, ".trash")
	if err := os.Mkdir(trashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trashDir, date.String()+".txt"), []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "second"} {
		if _, err := store.Put(ctx, date, text, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.Trash(ctx, date); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Trash(ctx, date); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("repeat trash error=%v", err)
	}
	files, err := os.ReadDir(trashDir)
	if err != nil {
		t.Fatal(err)
	}
	contents := make(map[string]bool)
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(trashDir, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		contents[string(data)] = true
	}
	if len(files) != 3 || !contents["legacy"] || !contents["first"] || !contents["second"] {
		t.Fatalf("trash copies=%v", contents)
	}
}

func TestCanceledMutationDoesNotChangeEntry(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	initial, err := store.Put(context.Background(), date, "original", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Put(ctx, date, "replacement", initial.Version); !errors.Is(err, context.Canceled) {
		t.Fatalf("put error=%v", err)
	}
	if err := store.Trash(ctx, date); !errors.Is(err, context.Canceled) {
		t.Fatalf("trash error=%v", err)
	}
	current, err := store.Get(context.Background(), date)
	if err != nil || current.Text != "original" {
		t.Fatalf("current=%+v error=%v", current, err)
	}
}

func TestMalformedFileIsNotSilentlyReplacedOrSkipped(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	date := civil.Date{Year: 2026, Month: 10, Day: 9}
	saved, err := store.Put(context.Background(), date, "valid", "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, journal.EntryPath(date))
	if err := os.WriteFile(path, []byte{0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(context.Background(), date); !errors.Is(err, journal.ErrInvalidText) {
		t.Fatalf("get error=%v", err)
	}
	if _, err := store.Previews(context.Background(), []civil.Date{date}, 40); !errors.Is(err, journal.ErrInvalidText) {
		t.Fatalf("preview error=%v", err)
	}
	if _, err := store.Put(context.Background(), date, "replacement", saved.Version); !errors.Is(err, journal.ErrInvalidText) {
		t.Fatalf("put error=%v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) != 1 || data[0] != 0xff {
		t.Fatal("malformed file changed")
	}
}
