package gateway

import "testing"

func TestGlobMatch(t *testing.T) {
	for _, tc := range []struct {
		pat, p string
		want   bool
	}{
		{"/wp-admin/*", "/wp-admin/x/y", true},
		{"/wp-admin/*", "/wp-admin", false},
		{"/api/v1/market-report", "/api/v1/market-report", true},
		{"/api/v1/market-report", "/api/v1/market-report/x", false},
		{"/exports/*.csv", "/exports/2026/a.csv", true},
		{"/exports/*.csv", "/exports/a.json", false},
		{"*", "/anything", true},
	} {
		if got := GlobMatch(tc.pat, tc.p); got != tc.want {
			t.Errorf("GlobMatch(%q, %q) = %v", tc.pat, tc.p, got)
		}
	}
}
