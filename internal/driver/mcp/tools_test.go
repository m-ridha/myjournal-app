package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/civil"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"myjournal-app/internal/core/journal"
	"myjournal-app/internal/driven/provider/local"
	"myjournal-app/internal/testutil"
)

type conflictOnceStore struct {
	journal.Store
	conflicted bool
	extraWrite string
}

func (s *conflictOnceStore) GetFresh(ctx context.Context, d journal.Date) (journal.Entry, error) {
	return s.Get(ctx, d)
}

func (s *conflictOnceStore) Put(ctx context.Context, d journal.Date, text string, base journal.Version) (journal.Entry, error) {
	if !s.conflicted {
		s.conflicted = true
		if _, err := s.Store.Put(ctx, d, s.extraWrite, base); err != nil {
			return journal.Entry{}, err
		}
	}
	return s.Store.Put(ctx, d, text, base)
}

func connectInMemoryTools(t *testing.T, version string, clk journal.Clock, svc JournalService) (*mcp.ClientSession, context.Context) {
	t.Helper()
	server := newMCPServer(version, clk)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	ctx := withJournalService(context.Background(), svc)
	serverSess, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSess.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	clientSess, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSess.Close() })

	return clientSess, ctx
}

func TestToolDefinitionsAndAnnotations(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	svc := journal.NewService(local.NewStore(t.TempDir()), clk)
	clientSess, ctx := connectInMemoryTools(t, "test-v1", clk, svc)

	listed, err := clientSess.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 5)

	byName := make(map[string]*mcp.Tool, len(listed.Tools))
	for _, tool := range listed.Tools {
		byName[tool.Name] = tool
	}

	for _, name := range []string{"list_entries", "get_calendar", "get_entry"} {
		tool := byName[name]
		require.NotNil(t, tool, "missing tool %s", name)
		require.NotNil(t, tool.Annotations)
		assert.True(t, tool.Annotations.ReadOnlyHint, name)
		assert.True(t, tool.Annotations.IdempotentHint, name)
		require.NotNil(t, tool.Annotations.OpenWorldHint, name)
		assert.False(t, *tool.Annotations.OpenWorldHint, name)
	}

	saveTool := byName["save_entry"]
	require.NotNil(t, saveTool)
	require.NotNil(t, saveTool.Annotations)
	assert.False(t, saveTool.Annotations.ReadOnlyHint)
	assert.True(t, saveTool.Annotations.IdempotentHint)
	require.NotNil(t, saveTool.Annotations.DestructiveHint)
	assert.False(t, *saveTool.Annotations.DestructiveHint)
	require.NotNil(t, saveTool.Annotations.OpenWorldHint)
	assert.False(t, *saveTool.Annotations.OpenWorldHint)
	assert.Contains(t, strings.ToLower(saveTool.Description), "replaces the entire")

	delTool := byName["delete_entry"]
	require.NotNil(t, delTool)
	require.NotNil(t, delTool.Annotations)
	assert.False(t, delTool.Annotations.ReadOnlyHint)
	assert.False(t, delTool.Annotations.IdempotentHint)
	require.NotNil(t, delTool.Annotations.DestructiveHint)
	assert.True(t, *delTool.Annotations.DestructiveHint)
	require.NotNil(t, delTool.Annotations.OpenWorldHint)
	assert.False(t, *delTool.Annotations.OpenWorldHint)
}

func TestJournalToolsCRUDCalendarAndTimezone(t *testing.T) {
	// 2026-12-02 18:00 UTC is 2026-12-03 01:00 in Asia/Jakarta and 2026-12-02 10:00 in America/Los_Angeles.
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)}
	store := local.NewStore(t.TempDir())
	svc := journal.NewService(store, clk)
	clientSess, ctx := connectInMemoryTools(t, "test-v1", clk, svc)

	// Missing entry returns exists=false cleanly without tool error.
	res, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_entry",
		Arguments: map[string]any{"date": "2026-12-02"},
	})
	require.NoError(t, err)
	assert.False(t, res.IsError)
	var missingOut entryOutput
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &missingOut))
	assert.False(t, missingOut.Exists)
	assert.Equal(t, "2026-12-02", missingOut.Date)

	// Save entry for 2026-12-03 fails in UTC (future) but succeeds in Asia/Jakarta.
	futureRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-03", "text": "Jakarta tomorrow"},
	})
	require.NoError(t, err)
	assert.True(t, futureRes.IsError)

	jakartaSave, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-03", "text": "Jakarta entry", "timezone": "Asia/Jakarta"},
	})
	require.NoError(t, err)
	assert.False(t, jakartaSave.IsError)
	var saved entryOutput
	require.NoError(t, json.Unmarshal([]byte(jakartaSave.Content[0].(*mcp.TextContent).Text), &saved))
	assert.True(t, saved.Exists)
	assert.Equal(t, "Jakarta entry", saved.Text)
	assert.NotEmpty(t, saved.Version)

	// Save another entry in UTC without base_version, then update without base_version.
	_, err = clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-01", "text": "First draft"},
	})
	require.NoError(t, err)

	updatedRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-01", "text": "Replaced text"},
	})
	require.NoError(t, err)
	assert.False(t, updatedRes.IsError)
	var updated entryOutput
	require.NoError(t, json.Unmarshal([]byte(updatedRes.Content[0].(*mcp.TextContent).Text), &updated))
	assert.Equal(t, "Replaced text", updated.Text)

	// Explicit stale base_version fails with conflict tool error.
	staleRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-01", "text": "Stale overwrite", "base_version": ""},
	})
	require.NoError(t, err)
	assert.True(t, staleRes.IsError)

	// list_entries returns newest-first previews.
	listRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "list_entries",
		Arguments: map[string]any{"page": 1, "size": 1},
	})
	require.NoError(t, err)
	assert.False(t, listRes.IsError)
	var listOut listEntriesOutput
	require.NoError(t, json.Unmarshal([]byte(listRes.Content[0].(*mcp.TextContent).Text), &listOut))
	assert.Equal(t, 1, listOut.Page)
	assert.Equal(t, 1, listOut.PageSize)
	assert.True(t, listOut.HasNext)
	require.Len(t, listOut.Entries, 1)
	assert.Equal(t, "2026-12-03", listOut.Entries[0].Date)
	assert.Equal(t, "Jakarta entry", listOut.Entries[0].Preview)

	// get_calendar defaults to current month in timezone and lists dates_with_entries.
	calRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_calendar",
		Arguments: map[string]any{"timezone": "Asia/Jakarta"},
	})
	require.NoError(t, err)
	assert.False(t, calRes.IsError)
	var calOut getCalendarOutput
	require.NoError(t, json.Unmarshal([]byte(calRes.Content[0].(*mcp.TextContent).Text), &calOut))
	assert.Equal(t, 2026, calOut.Year)
	assert.Equal(t, 12, calOut.Month)
	assert.Equal(t, "2026-12-03", calOut.Today)
	assert.Equal(t, []string{"2026-12-01", "2026-12-03"}, calOut.DatesWithEntries)

	// get_entry with fresh=true reads current content.
	getRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_entry",
		Arguments: map[string]any{"date": "2026-12-01", "fresh": true},
	})
	require.NoError(t, err)
	assert.False(t, getRes.IsError)
	var gotEntry entryOutput
	require.NoError(t, json.Unmarshal([]byte(getRes.Content[0].(*mcp.TextContent).Text), &gotEntry))
	assert.Equal(t, "Replaced text", gotEntry.Text)

	// delete_entry removes entry and errors on second delete (ErrNotFound).
	delRes, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "delete_entry",
		Arguments: map[string]any{"date": "2026-12-01"},
	})
	require.NoError(t, err)
	assert.False(t, delRes.IsError)

	delAgain, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "delete_entry",
		Arguments: map[string]any{"date": "2026-12-01"},
	})
	require.NoError(t, err)
	assert.True(t, delAgain.IsError)
}

func TestSaveEntryRetriesOnceOnConflictWhenBaseVersionOmitted(t *testing.T) {
	clk := &testutil.StubClock{Time: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	baseStore := local.NewStore(t.TempDir())
	date := civil.Date{Year: 2026, Month: 12, Day: 1}
	_, err := baseStore.Put(context.Background(), date, "initial", "")
	require.NoError(t, err)

	wrapper := &conflictOnceStore{Store: baseStore, extraWrite: "concurrent-edit"}
	svc := journal.NewService(wrapper, clk)
	clientSess, ctx := connectInMemoryTools(t, "test-v1", clk, svc)

	res, err := clientSess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "save_entry",
		Arguments: map[string]any{"date": "2026-12-01", "text": "retried-save"},
	})
	require.NoError(t, err)
	assert.False(t, res.IsError)

	var out entryOutput
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out))
	assert.Equal(t, "retried-save", out.Text)
}

func TestToolErrorSanitization(t *testing.T) {
	assert.NotContains(t, toolError(errors.New("raw google oauth token xyz")).Error(), "xyz")
	assert.Equal(t, "authentication required; please reconnect your account", toolError(journal.ErrAuthRequired).Error())
	assert.Equal(t, "future date is not allowed", toolError(journal.ErrFutureDate).Error())
	assert.Equal(t, "invalid date", toolError(journal.ErrInvalidDate).Error())
	assert.Equal(t, "entry text must be valid UTF-8", toolError(journal.ErrInvalidText).Error())
	assert.Equal(t, "invalid pagination parameters", toolError(journal.ErrInvalidPagination).Error())
	assert.Equal(t, "entry not found", toolError(journal.ErrNotFound).Error())
	assert.Equal(t, "journal storage is temporarily unavailable", toolError(journal.ErrUnavailable).Error())
}
