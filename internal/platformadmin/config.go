package platformadmin

import (
	"fmt"
	"net/netip"
	"os"
	"strings"
)

const DefaultAllowCIDRs = "127.0.0.1/32,::1/128"

// Config controls network exposure and IP allowlisting for the isolated
// Platform SuperAdmin contour.
type Config struct {
	Enabled    bool
	AllowCIDRs []netip.Prefix
	BindAddr   string
}

// ConfigFromEnv parses FLOWOPS_SUPERADMIN_ENABLED, FLOWOPS_SUPERADMIN_ALLOW_CIDRS,
// and FLOWOPS_SUPERADMIN_BIND_ADDR.
//
// SuperAdmin is disabled by default (FLOWOPS_SUPERADMIN_ENABLED=false) and
// restricted to loopback (127.0.0.1/32,::1/128) unless configured otherwise.
func ConfigFromEnv() (Config, error) {
	enabled := parseEnvBool(os.Getenv("FLOWOPS_SUPERADMIN_ENABLED"))
	rawCIDRs := strings.TrimSpace(os.Getenv("FLOWOPS_SUPERADMIN_ALLOW_CIDRS"))
	if rawCIDRs == "" {
		rawCIDRs = DefaultAllowCIDRs
	}
	prefixes, err := ParseAllowCIDRs(rawCIDRs)
	if err != nil {
		return Config{}, fmt.Errorf("FLOWOPS_SUPERADMIN_ALLOW_CIDRS: %w", err)
	}
	return Config{
		Enabled:    enabled,
		AllowCIDRs: prefixes,
		BindAddr:   strings.TrimSpace(os.Getenv("FLOWOPS_SUPERADMIN_BIND_ADDR")),
	}, nil
}

// ParseAllowCIDRs parses a comma-separated list of IPv4/IPv6 CIDR blocks or
// bare IP addresses. Bare IPs are converted into host prefixes (/32 or /128).
func ParseAllowCIDRs(raw string) ([]netip.Prefix, error) {
	parts := strings.Split(raw, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		if strings.Contains(token, "/") {
			prefix, err := netip.ParsePrefix(token)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q: %w", token, err)
			}
			addr := prefix.Addr().Unmap()
			if addr.Is4() && prefix.Addr().Is4In6() {
				bits := prefix.Bits() - 96
				if bits < 0 {
					bits = 0
				}
				prefix = netip.PrefixFrom(addr, bits).Masked()
			} else {
				prefix = prefix.Masked()
			}
			prefixes = append(prefixes, prefix)
			continue
		}
		addr, err := netip.ParseAddr(token)
		if err != nil {
			return nil, fmt.Errorf("invalid IP %q: %w", token, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	if len(prefixes) == 0 {
		return nil, fmt.Errorf("at least one CIDR or IP must be configured")
	}
	return prefixes, nil
}

// IPAllowed reports whether rawIP belongs to at least one configured CIDR.
func (c Config) IPAllowed(rawIP string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(rawIP))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range c.AllowCIDRs {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func parseEnvBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
