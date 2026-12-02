package mcp

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"cloud.google.com/go/civil"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"myjournal-app/internal/core/journal"
)

type serviceContextKey struct{}

// withJournalService attaches an authenticated JournalService to ctx for tool execution.
func withJournalService(ctx context.Context, service JournalService) context.Context {
	return context.WithValue(ctx, serviceContextKey{}, service)
}

func journalServiceFromContext(ctx context.Context) (JournalService, bool) {
	service, ok := ctx.Value(serviceContextKey{}).(JournalService)
	return service, ok && service != nil
}

type listEntriesInput struct {
	Page     *int   `json:"page,omitempty" jsonschema:"Page number (1-10000, default 1)"`
	Size     *int   `json:"size,omitempty" jsonschema:"Entries per page (1-100, default 10)"`
	TimeZone string `json:"timezone,omitempty" jsonschema:"Optional IANA timezone (defaults to UTC)"`
}

type listEntryItem struct {
	Date    string `json:"date"`
	Preview string `json:"preview"`
}

type listEntriesOutput struct {
	Page     int             `json:"page"`
	PageSize int             `json:"page_size"`
	HasNext  bool            `json:"has_next"`
	Entries  []listEntryItem `json:"entries"`
}

type getCalendarInput struct {
	Month    string `json:"month,omitempty" jsonschema:"Optional month in YYYY-MM format (defaults to current month in timezone)"`
	TimeZone string `json:"timezone,omitempty" jsonschema:"Optional IANA timezone (defaults to UTC)"`
}

type getCalendarOutput struct {
	Year             int      `json:"year"`
	Month            int      `json:"month"`
	Today            string   `json:"today"`
	DatesWithEntries []string `json:"dates_with_entries"`
}

type getEntryInput struct {
	Date     string `json:"date" jsonschema:"Entry date in YYYY-MM-DD format"`
	Fresh    bool   `json:"fresh,omitempty" jsonschema:"Bypass short-lived cache to read fresh state from storage"`
	TimeZone string `json:"timezone,omitempty" jsonschema:"Optional IANA timezone (defaults to UTC)"`
}

type saveEntryInput struct {
	Date        string  `json:"date" jsonschema:"Entry date in YYYY-MM-DD format"`
	Text        string  `json:"text" jsonschema:"Full plain-text UTF-8/LF content; replaces the entire day's entry"`
	BaseVersion *string `json:"base_version,omitempty" jsonschema:"Optional optimistic concurrency version from get_entry; omit to read fresh and save"`
	TimeZone    string  `json:"timezone,omitempty" jsonschema:"Optional IANA timezone (defaults to UTC)"`
}

type entryOutput struct {
	Date    string `json:"date"`
	Exists  bool   `json:"exists"`
	Text    string `json:"text"`
	Version string `json:"version"`
}

type deleteEntryInput struct {
	Date     string `json:"date" jsonschema:"Entry date in YYYY-MM-DD format"`
	TimeZone string `json:"timezone,omitempty" jsonschema:"Optional IANA timezone (defaults to UTC)"`
}

type deleteEntryOutput struct {
	Date    string `json:"date"`
	Deleted bool   `json:"deleted"`
}

func newMCPServer(version string, clk journal.Clock) *mcp.Server {
	now := time.Now
	if clk != nil {
		now = clk.Now
	}

	server := mcp.NewServer(&mcp.Implementation{
		Name:    "myjournal",
		Version: version,
	}, nil)

	registerListEntriesTool(server)
	registerGetCalendarTool(server, now)
	registerGetEntryTool(server, now)
	registerSaveEntryTool(server, now)
	registerDeleteEntryTool(server, now)

	return server
}

func registerListEntriesTool(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_entries",
		Description: "List journal entries newest-first with short text previews.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:   true,
			IdempotentHint: true,
			OpenWorldHint:  boolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listEntriesInput) (*mcp.CallToolResult, listEntriesOutput, error) {
		service, ok := journalServiceFromContext(ctx)
		if !ok {
			return nil, listEntriesOutput{}, toolError(journal.ErrAuthRequired)
		}

		ctx = journal.WithTimeZone(ctx, journal.ParseTimeZone(in.TimeZone))

		page := 1
		if in.Page != nil {
			page = *in.Page
		}
		size := 10
		if in.Size != nil {
			size = *in.Size
		}

		result, err := service.ListEntries(ctx, page, size)
		if err != nil {
			return nil, listEntriesOutput{}, toolError(err)
		}

		entries := make([]listEntryItem, 0, len(result.Items))
		for _, item := range result.Items {
			entries = append(entries, listEntryItem{
				Date:    item.Date.String(),
				Preview: item.Preview,
			})
		}

		return nil, listEntriesOutput{
			Page:     result.Page,
			PageSize: result.PageSize,
			HasNext:  result.HasNext,
			Entries:  entries,
		}, nil
	})
}

func registerGetCalendarTool(server *mcp.Server, now func() time.Time) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_calendar",
		Description: "Return dates with journal entries for a given YYYY-MM month.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:   true,
			IdempotentHint: true,
			OpenWorldHint:  boolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getCalendarInput) (*mcp.CallToolResult, getCalendarOutput, error) {
		service, ok := journalServiceFromContext(ctx)
		if !ok {
			return nil, getCalendarOutput{}, toolError(journal.ErrAuthRequired)
		}

		loc := journal.ParseTimeZone(in.TimeZone)
		ctx = journal.WithTimeZone(ctx, loc)

		today := civil.DateOf(now().In(loc))
		year, month := today.Year, today.Month
		if in.Month != "" {
			if len(in.Month) != 7 {
				return nil, getCalendarOutput{}, toolError(journal.ErrInvalidDate)
			}
			parsed, err := time.Parse("2006-01", in.Month)
			if err != nil || parsed.Year() < 1 {
				return nil, getCalendarOutput{}, toolError(journal.ErrInvalidDate)
			}
			year, month = parsed.Year(), parsed.Month()
		}

		view, err := service.Month(ctx, year, month)
		if err != nil {
			return nil, getCalendarOutput{}, toolError(err)
		}

		datesWithEntries := make([]string, 0)
		for _, week := range view.Weeks {
			for _, day := range week {
				if day.InMonth && day.HasEntry {
					datesWithEntries = append(datesWithEntries, day.Date.String())
				}
			}
		}

		return nil, getCalendarOutput{
			Year:             view.Year,
			Month:            int(view.Month),
			Today:            today.String(),
			DatesWithEntries: datesWithEntries,
		}, nil
	})
}

func registerGetEntryTool(server *mcp.Server, now func() time.Time) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_entry",
		Description: "Read a single journal entry by YYYY-MM-DD date.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:   true,
			IdempotentHint: true,
			OpenWorldHint:  boolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getEntryInput) (*mcp.CallToolResult, entryOutput, error) {
		service, ok := journalServiceFromContext(ctx)
		if !ok {
			return nil, entryOutput{}, toolError(journal.ErrAuthRequired)
		}

		loc := journal.ParseTimeZone(in.TimeZone)
		ctx = journal.WithTimeZone(ctx, loc)

		date, err := parseEntryDate(in.Date)
		if err != nil {
			return nil, entryOutput{}, toolError(err)
		}
		if err := journal.ValidateEntryDate(date, civil.DateOf(now().In(loc))); err != nil {
			return nil, entryOutput{}, toolError(err)
		}

		open := service.Open
		if in.Fresh {
			open = service.OpenFresh
		}

		entry, err := open(ctx, date)
		if err != nil {
			if errors.Is(err, journal.ErrNotFound) {
				return nil, entryOutput{Date: date.String(), Exists: false}, nil
			}
			return nil, entryOutput{}, toolError(err)
		}

		return nil, entryOutput{
			Date:    entry.Date.String(),
			Exists:  entry.Exists,
			Text:    entry.Text,
			Version: string(entry.Version),
		}, nil
	})
}

func registerSaveEntryTool(server *mcp.Server, now func() time.Time) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "save_entry",
		Description: "Create or update a journal entry for a past or current date. The text parameter replaces the entire day's entry. Provide base_version for strict optimistic concurrency, or omit it to read fresh and save.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: boolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   boolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in saveEntryInput) (*mcp.CallToolResult, entryOutput, error) {
		service, ok := journalServiceFromContext(ctx)
		if !ok {
			return nil, entryOutput{}, toolError(journal.ErrAuthRequired)
		}

		loc := journal.ParseTimeZone(in.TimeZone)
		ctx = journal.WithTimeZone(ctx, loc)

		date, err := parseEntryDate(in.Date)
		if err != nil {
			return nil, entryOutput{}, toolError(err)
		}
		if err := journal.ValidateEntryDate(date, civil.DateOf(now().In(loc))); err != nil {
			return nil, entryOutput{}, toolError(err)
		}
		if !utf8.ValidString(in.Text) {
			return nil, entryOutput{}, toolError(journal.ErrInvalidText)
		}

		entry, err := saveEntryWithOptionalBase(ctx, service, date, in.Text, in.BaseVersion)
		if err != nil {
			return nil, entryOutput{}, toolError(err)
		}

		return nil, entryOutput{
			Date:    entry.Date.String(),
			Exists:  entry.Exists,
			Text:    entry.Text,
			Version: string(entry.Version),
		}, nil
	})
}

func registerDeleteEntryTool(server *mcp.Server, now func() time.Time) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "delete_entry",
		Description: "Move a journal entry for a past or current date to Trash.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: boolPtr(true),
			IdempotentHint:  false,
			OpenWorldHint:   boolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in deleteEntryInput) (*mcp.CallToolResult, deleteEntryOutput, error) {
		service, ok := journalServiceFromContext(ctx)
		if !ok {
			return nil, deleteEntryOutput{}, toolError(journal.ErrAuthRequired)
		}

		loc := journal.ParseTimeZone(in.TimeZone)
		ctx = journal.WithTimeZone(ctx, loc)

		date, err := parseEntryDate(in.Date)
		if err != nil {
			return nil, deleteEntryOutput{}, toolError(err)
		}
		if err := journal.ValidateEntryDate(date, civil.DateOf(now().In(loc))); err != nil {
			return nil, deleteEntryOutput{}, toolError(err)
		}

		if err := service.Delete(ctx, date); err != nil {
			return nil, deleteEntryOutput{}, toolError(err)
		}

		return nil, deleteEntryOutput{
			Date:    date.String(),
			Deleted: true,
		}, nil
	})
}

func saveEntryWithOptionalBase(ctx context.Context, service JournalService, date civil.Date, text string, baseVersion *string) (journal.Entry, error) {
	if baseVersion != nil {
		return service.Save(ctx, date, text, journal.Version(*baseVersion))
	}

	base, err := readFreshVersion(ctx, service, date)
	if err != nil {
		return journal.Entry{}, err
	}
	entry, err := service.Save(ctx, date, text, base)
	if !errors.Is(err, journal.ErrConflict) {
		return entry, err
	}

	base, err = readFreshVersion(ctx, service, date)
	if err != nil {
		return journal.Entry{}, err
	}
	return service.Save(ctx, date, text, base)
}

func readFreshVersion(ctx context.Context, service JournalService, date civil.Date) (journal.Version, error) {
	current, err := service.OpenFresh(ctx, date)
	if err != nil {
		if errors.Is(err, journal.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return current.Version, nil
}

func parseEntryDate(raw string) (civil.Date, error) {
	if len(raw) != len(time.DateOnly) {
		return civil.Date{}, journal.ErrInvalidDate
	}
	parsed, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		return civil.Date{}, journal.ErrInvalidDate
	}
	date := civil.DateOf(parsed)
	if !date.IsValid() || date.Year < 1 || date.Year > 9999 {
		return civil.Date{}, journal.ErrInvalidDate
	}
	return date, nil
}

func toolError(err error) error {
	switch {
	case errors.Is(err, journal.ErrAuthRequired):
		return errors.New("authentication required; please reconnect your account")
	case errors.Is(err, journal.ErrFutureDate):
		return errors.New("future date is not allowed")
	case errors.Is(err, journal.ErrInvalidDate):
		return errors.New("invalid date")
	case errors.Is(err, journal.ErrInvalidText):
		return errors.New("entry text must be valid UTF-8")
	case errors.Is(err, journal.ErrInvalidPagination):
		return errors.New("invalid pagination parameters")
	case errors.Is(err, journal.ErrNotFound):
		return errors.New("entry not found")
	case errors.Is(err, journal.ErrConflict):
		return errors.New("entry changed elsewhere; fetch the latest version and retry")
	case errors.Is(err, journal.ErrUnavailable):
		return errors.New("journal storage is temporarily unavailable")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("request timed out")
	case errors.Is(err, context.Canceled):
		return errors.New("request canceled")
	default:
		return errors.New("unable to complete journal operation")
	}
}

func boolPtr(v bool) *bool {
	return &v
}
