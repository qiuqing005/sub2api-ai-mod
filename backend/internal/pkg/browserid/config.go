package browserid

import (
	"fmt"
	"os"
	"strconv"
)

// Deployment budgets may be reduced without increasing the hard safety caps.
func LimitsFromEnvironment() (PoolLimits, error) {
	limits := DefaultPoolLimits()
	for _, entry := range []struct {
		name    string
		value   *int
		maximum int
	}{
		{"BROWSER_ID_MAX_CLIENTS", &limits.Clients, 512},
		{"BROWSER_ID_MAX_OVERFLOW", &limits.Overflow, 64},
		{"BROWSER_ID_MAX_COOKIE_JARS", &limits.Jars, 2048},
		{"BROWSER_ID_COOKIE_MAX_ENTRIES", &limits.Cookie.Entries, 128},
		{"BROWSER_ID_COOKIE_MAX_BYTES", &limits.Cookie.Bytes, 32768},
		{"BROWSER_ID_COOKIE_MAX_SINGLE_BYTES", &limits.Cookie.CookieBytes, 8192},
	} {
		if text := os.Getenv(entry.name); text != "" {
			value, err := strconv.Atoi(text)
			if err != nil || value < 0 || value > entry.maximum {
				return limits, fmt.Errorf("invalid %s", entry.name)
			}
			*entry.value = value
		}
	}
	return limits, nil
}
