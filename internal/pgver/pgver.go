package pgver

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// DefaultMajor is the recommended major for a new installation. It is
// independent of both the latest catalog entry and Pigsty template defaults.
const DefaultMajor = 19

var (
	// BetaMajor is the current beta/testing major accepted by opt-in
	// build/install/config flows (PG 20 testing/devel). Zero disables beta handling.
	BetaMajor = 20
	// ActiveMajors is the stable support window used for catalog display,
	// availability matrices, build defaults, and Pigsty configuration.
	ActiveMajors = []int{19, 18, 17, 16, 15}
	// LegacyMajors retains EOL majors that remain explicitly operable via -v,
	// pgN* aliases, removal protection, and local detection.
	LegacyMajors = []int{14, 13, 12, 11, 10}
)

// IsActive reports whether ver is in the active support window.
func IsActive(ver int) bool {
	return slices.Contains(ActiveMajors, ver)
}

// IsBeta reports whether ver is the current beta placeholder (outside the active window).
func IsBeta(ver int) bool {
	return BetaMajor > 0 && ver == BetaMajor && !IsActive(ver)
}

// IsLegacy reports whether ver is a retained EOL major kept for explicit operations.
func IsLegacy(ver int) bool {
	return slices.Contains(LegacyMajors, ver) && !IsActive(ver) && !IsBeta(ver)
}

// IsInstallable reports whether ver is within the active or opt-in beta window.
func IsInstallable(ver int) bool {
	return IsActive(ver) || IsBeta(ver)
}

// IsKnown reports whether ver is active, beta, or a retained legacy major.
func IsKnown(ver int) bool {
	return IsInstallable(ver) || IsLegacy(ver)
}

// SupportsOS reports whether osCode supports the specified PostgreSQL major version.
// EL 8 and Debian 11 stop at PG 18 (PG 19+ packages are unavailable on those platforms);
// EL 7 stops at PG 15. Empty or unrecognized OS codes impose no extra upper bound.
func SupportsOS(osCode string, ver int) bool {
	if ver <= 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(osCode)) {
	case "el8", "d11":
		return ver < 19
	case "el7":
		return ver <= 15
	default:
		return true
	}
}

// DefaultForOS caps the recommended major at the platform's PGDG limit.
// Explicitly selected private kernels have their own availability rules.
func DefaultForOS(osCode string) int {
	for _, major := range ActiveMajors {
		if major <= DefaultMajor && SupportsOS(osCode, major) {
			return major
		}
	}
	return 0
}

// SupportsKernelOS includes private kernels built independently of PGDG.
func SupportsKernelOS(osCode string, major int, kernel string) bool {
	return SupportsOS(osCode, major) || ((kernel == "ivorysql" || kernel == "ivorysql-contrib") && osCode == "el8" && major == 19)
}

// DefaultPGTDEMajor selects the preferred kernel recipe on the target OS.
func DefaultPGTDEMajor(osCode string) int {
	if SupportsOS(osCode, 19) {
		return 19
	}
	return 18
}

// IsInstallableForOS reports whether ver is installable and supported on osCode.
func IsInstallableForOS(osCode string, ver int) bool {
	return IsInstallable(ver) && SupportsOS(osCode, ver)
}

// ActiveForOS returns active PG major versions supported on osCode (descending).
func ActiveForOS(osCode string) []int {
	versions := make([]int, 0, len(ActiveMajors))
	for _, v := range ActiveMajors {
		if SupportsOS(osCode, v) {
			versions = append(versions, v)
		}
	}
	return versions
}

// ActiveAscForOS returns active PG major versions supported on osCode (ascending).
func ActiveAscForOS(osCode string) []int {
	versions := ActiveForOS(osCode)
	sort.Ints(versions)
	return versions
}

// InstallableStringForOS returns a comma-separated ascending list of installable
// PG major versions supported on osCode.
func InstallableStringForOS(osCode string) string {
	asc := InstallableAsc()
	parts := make([]string, 0, len(asc))
	for _, v := range asc {
		if SupportsOS(osCode, v) {
			parts = append(parts, strconv.Itoa(v))
		}
	}
	return strings.Join(parts, ",")
}

// KnownMajors returns all active, beta, and retained legacy majors (descending, deduplicated).
func KnownMajors() []int {
	seen := make(map[int]bool, len(ActiveMajors)+len(LegacyMajors)+1)
	var result []int
	add := func(v int) {
		if v > 0 && !seen[v] {
			seen[v] = true
			result = append(result, v)
		}
	}
	if IsBeta(BetaMajor) {
		add(BetaMajor)
	}
	for _, v := range ActiveMajors {
		add(v)
	}
	for _, v := range LegacyMajors {
		add(v)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(result)))
	return result
}

// LatestMajor returns the maximum active PG major version.
func LatestMajor() int {
	latest := 0
	for _, v := range ActiveMajors {
		if v > latest {
			latest = v
		}
	}
	return latest
}

// ActiveStrings returns active versions as string slice (descending).
func ActiveStrings() []string {
	result := make([]string, len(ActiveMajors))
	for i, v := range ActiveMajors {
		result[i] = strconv.Itoa(v)
	}
	return result
}

// InstallableAsc returns installable PG versions sorted ascending.
func InstallableAsc() []int {
	versions := make([]int, 0, len(ActiveMajors)+1)
	for _, v := range ActiveMajors {
		if v > 0 && !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	if IsBeta(BetaMajor) && !slices.Contains(versions, BetaMajor) {
		versions = append(versions, BetaMajor)
	}
	sort.Ints(versions)
	return versions
}

// InstallableString returns a comma-separated string of installable PG versions.
func InstallableString() string {
	asc := InstallableAsc()
	parts := make([]string, len(asc))
	for i, v := range asc {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

// Parse parses the major and minor PostgreSQL version from a version string.
func Parse(input string) (int, int, error) {
	s := strings.TrimSpace(input)

	// 1. Find the index of the first digit in the string.
	startIdx := -1
	for i, r := range s {
		if unicode.IsDigit(r) {
			startIdx = i
			break
		}
	}
	if startIdx == -1 {
		return 0, 0, fmt.Errorf("no digits found in %q", input)
	}

	// 2. Collect digits starting from startIdx to determine the major version.
	//    If more than two digits are found, report an error.
	endIdx := startIdx
	digitCount := 0
	for ; endIdx < len(s); endIdx++ {
		if !unicode.IsDigit(rune(s[endIdx])) {
			break
		}
		digitCount++
		if digitCount > 2 {
			return 0, 0, fmt.Errorf("the first number in %q has more than two digits, likely >= 100", input)
		}
	}

	majorStr := s[startIdx:endIdx]
	major, err := strconv.Atoi(majorStr)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid major version %q: %v", majorStr, err)
	}
	if major < 1 || major > 99 {
		return 0, 0, fmt.Errorf("major version %d is out of range [1..99]", major)
	}

	// 3. Check if a '.' immediately followed by digits exists within the same
	//    version token (before any whitespace or parenthesized build metadata);
	//    default to minor=0 if not.
	minor := 0
	leftover := s[endIdx:]
	if sepIdx := strings.IndexFunc(leftover, func(r rune) bool {
		return unicode.IsSpace(r) || r == '('
	}); sepIdx >= 0 {
		leftover = leftover[:sepIdx]
	}

	dotIdx := strings.IndexByte(leftover, '.')
	if dotIdx < 0 {
		return major, 0, nil
	}

	restAfterDot := leftover[dotIdx+1:]
	if restAfterDot == "" || !unicode.IsDigit(rune(restAfterDot[0])) {
		return major, 0, nil
	}

	digitsForMinor := 0
	minorStrBuilder := strings.Builder{}
	for _, r := range restAfterDot {
		if !unicode.IsDigit(r) {
			break
		}
		minorStrBuilder.WriteRune(r)
		digitsForMinor++
	}
	if digitsForMinor == 0 {
		return major, 0, nil
	}

	if m, err := strconv.Atoi(minorStrBuilder.String()); err == nil {
		minor = m
	}

	return major, minor, nil
}
