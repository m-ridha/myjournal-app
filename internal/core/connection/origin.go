package connection

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// ValidateLocalOrigin limits development connections to exact loopback hosts.
func ValidateLocalOrigin(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return fmt.Errorf("requires an absolute localhost APP_BASE_URL")
	}
	if IsLoopbackHost(parsed.Hostname()) {
		return nil
	}
	return fmt.Errorf("requires an absolute localhost APP_BASE_URL")
}

// IsLoopbackHost reports whether host is localhost or a loopback IP literal.
func IsLoopbackHost(host string) bool {
	normalized := strings.TrimSuffix(strings.ToLower(host), ".")
	if normalized == "localhost" {
		return true
	}
	ip := net.ParseIP(normalized)
	return ip != nil && ip.IsLoopback()
}
