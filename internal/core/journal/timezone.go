package journal

import (
	"context"
	"time"
)

type timeZoneKey struct{}

// WithTimeZone supplies the resolved user location without coupling the domain
// to HTTP or browser cookies. Missing/nil locations use UTC.
func WithTimeZone(ctx context.Context, location *time.Location) context.Context {
	if location == nil {
		location = time.UTC
	}
	return context.WithValue(ctx, timeZoneKey{}, location)
}

// ParseTimeZone resolves an IANA location name. Missing, oversized, invalid,
// and host-dependent Local values fall back to UTC.
func ParseTimeZone(name string) *time.Location {
	if name == "" || len(name) > 128 || name == "Local" {
		return time.UTC
	}
	parsed, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return parsed
}

// TimeZone returns the location resolved for this operation, or UTC.
func TimeZone(ctx context.Context) *time.Location {
	if location, ok := ctx.Value(timeZoneKey{}).(*time.Location); ok && location != nil {
		return location
	}
	return time.UTC
}
