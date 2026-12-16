package updater

import (
	"regexp"
	"strings"
)

// Compare numeric identifiers as decimal strings to avoid integer overflow.
var versionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
var numeric = regexp.MustCompile(`^[0-9]+$`)

func parseVersion(v string) []string {
	parts := versionPattern.FindStringSubmatch(v)
	if parts == nil {
		return nil
	}
	ids := parts[1:4:4]
	if parts[4] != "" {
		for _, p := range strings.Split(parts[4], ".") {
			if numeric.MatchString(p) && len(p) > 1 && p[0] == '0' {
				return nil
			}
			ids = append(ids, p)
		}
	}
	return ids
}

func newer(candidate, current string) bool {
	a, b := parseVersion(candidate), parseVersion(current)
	if a == nil || b == nil {
		return false
	}
	for i := 0; i < min(len(a), len(b)); i++ {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		nx, ny := numeric.MatchString(x), numeric.MatchString(y)
		if nx != ny {
			return ny
		}
		if nx && len(x) != len(y) {
			return len(x) > len(y)
		}
		return x > y
	}
	if len(a) == 3 || len(b) == 3 {
		return len(a) < len(b)
	}
	return len(a) > len(b)
}
