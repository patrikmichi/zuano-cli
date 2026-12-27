package tunnel

import "testing"

func TestCompareVersionsOrdersPreReleases(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.4.0-rc1", "1.4.0", -1},
		{"1.4.0", "1.4.0-rc1", 1},
		{"1.4.0-rc1", "1.4.0-rc2", -1},
		{"1.4.0-rc.2", "1.4.0-rc.10", -1},
		{"1.4.0-1", "1.4.0-alpha", -1},
		{"1.4.0+build5", "1.4.0", 0},
		{"1.4.1-rc1", "1.4.0", 1},
		{"v1.4.0", "1.4.0", 0},
	} {
		if got, ok := CompareVersions(tc.a, tc.b); !ok || got != tc.want {
			t.Errorf("%s vs %s = %d, %v; want %d", tc.a, tc.b, got, ok, tc.want)
		}
	}
}
