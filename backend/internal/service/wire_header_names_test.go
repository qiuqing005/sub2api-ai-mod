package service

import (
	"net/http"
	"strings"
)

// Used by both default and unit-tagged suites. Ignore transport-added headers.
func codexProbeHeaderNames(h http.Header) []string {
	got := make([]string, 0, len(h))
	for key := range h {
		lower := strings.ToLower(key)
		if lower != "accept-encoding" && lower != "content-length" && lower != "connection" {
			got = append(got, lower)
		}
	}
	return got
}
