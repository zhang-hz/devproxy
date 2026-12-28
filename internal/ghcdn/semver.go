package ghcdn

import (
	"strconv"
	"strings"
)

type semver struct {
	major int
	minor int
	patch int
	pre   []preRelease
}

type preRelease struct {
	numeric bool
	number  int
	text    string
}

// parseSemver parses x.y.z with optional leading v/V, prerelease, and build
// metadata. Build metadata is validated but ignored for precedence.
func parseSemver(raw string) (semver, bool) {
	s := raw
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" {
		return semver{}, false
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		if !validIdentifiers(s[i+1:]) {
			return semver{}, false
		}
		s = s[:i]
	}
	var preRaw string
	if i := strings.IndexByte(s, '-'); i >= 0 {
		preRaw = s[i+1:]
		s = s[:i]
		if preRaw == "" {
			return semver{}, false
		}
	}
	core := strings.Split(s, ".")
	if len(core) != 3 {
		return semver{}, false
	}
	major, ok := parseSemverNumber(core[0])
	if !ok {
		return semver{}, false
	}
	minor, ok := parseSemverNumber(core[1])
	if !ok {
		return semver{}, false
	}
	patch, ok := parseSemverNumber(core[2])
	if !ok {
		return semver{}, false
	}
	v := semver{major: major, minor: minor, patch: patch}
	if preRaw != "" {
		for _, id := range strings.Split(preRaw, ".") {
			if id == "" {
				return semver{}, false
			}
			numeric := true
			for _, c := range id {
				if (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && c != '-' {
					return semver{}, false
				}
				if c < '0' || c > '9' {
					numeric = false
				}
			}
			pr := preRelease{numeric: numeric, text: id}
			if numeric {
				n, ok := parseSemverNumber(id)
				if !ok {
					return semver{}, false
				}
				pr.number = n
			}
			v.pre = append(v.pre, pr)
		}
	}
	return v, true
}

func parseSemverNumber(s string) (int, bool) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func validIdentifiers(s string) bool {
	if s == "" {
		return false
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return false
		}
		for _, c := range id {
			if (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && c != '-' {
				return false
			}
		}
	}
	return true
}

func (v semver) compare(other semver) int {
	for _, pair := range [][2]int{{v.major, other.major}, {v.minor, other.minor}, {v.patch, other.patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	if len(v.pre) == 0 && len(other.pre) == 0 {
		return 0
	}
	if len(v.pre) == 0 {
		return 1
	}
	if len(other.pre) == 0 {
		return -1
	}
	for i := 0; i < len(v.pre) && i < len(other.pre); i++ {
		a, b := v.pre[i], other.pre[i]
		if a.numeric && b.numeric {
			if a.number < b.number {
				return -1
			}
			if a.number > b.number {
				return 1
			}
			continue
		}
		if a.numeric != b.numeric {
			if a.numeric {
				return -1
			}
			return 1
		}
		if a.text < b.text {
			return -1
		}
		if a.text > b.text {
			return 1
		}
	}
	if len(v.pre) < len(other.pre) {
		return -1
	}
	if len(v.pre) > len(other.pre) {
		return 1
	}
	return 0
}

type versionRange struct {
	major    int
	minor    int
	hasMinor bool
}

// parseVersionRange parses the jsDelivr-style shorthand @3 and @3.6. Full
// semver comparator ranges are intentionally not part of this route.
func parseVersionRange(selector string) (versionRange, bool) {
	s := selector
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" {
		return versionRange{}, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return versionRange{}, false
	}
	major, ok := parseSemverNumber(parts[0])
	if !ok {
		return versionRange{}, false
	}
	out := versionRange{major: major}
	if len(parts) == 2 {
		minor, ok := parseSemverNumber(parts[1])
		if !ok {
			return versionRange{}, false
		}
		out.minor = minor
		out.hasMinor = true
	}
	return out, true
}

func (r versionRange) matches(v semver) bool {
	if v.major != r.major {
		return false
	}
	return !r.hasMinor || v.minor == r.minor
}

// preferTag breaks semver ties deterministically. A tag without a leading v
// wins so @latest does not depend on tag insertion order.
func preferTag(a, b string) bool {
	av := strings.HasPrefix(a, "v") || strings.HasPrefix(a, "V")
	bv := strings.HasPrefix(b, "v") || strings.HasPrefix(b, "V")
	if av != bv {
		return !av
	}
	return a < b
}
