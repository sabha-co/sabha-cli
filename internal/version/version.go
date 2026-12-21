// Package version names this build of sabha.
package version

import (
	"runtime"
	"strconv"
	"strings"
)

// Version is the release this source is heading for. Release builds set it from
// the tag. It stays a plain semantic version because Sabha refuses a connector
// whose version it can't compare against its minimum.
var Version = "0.1.0"

// UserAgent is how sabha introduces itself to a workspace.
func UserAgent() string {
	return "sabha/" + Version + " (" + runtime.GOOS + "; " + runtime.GOARCH + ")"
}

// Compare orders two x.y.z versions, -1, 0 or 1, ignoring a leading v and any
// suffix after the patch number. It reports false when either isn't one.
func Compare(a, b string) (int, bool) {
	first, ok := parse(a)
	if !ok {
		return 0, false
	}
	second, ok := parse(b)
	if !ok {
		return 0, false
	}
	for i := range first {
		switch {
		case first[i] < second[i]:
			return -1, true
		case first[i] > second[i]:
			return 1, true
		}
	}
	return 0, true
}

func parse(text string) ([3]int, bool) {
	var parts [3]int
	text = strings.TrimPrefix(strings.TrimSpace(text), "v")
	if cut := strings.IndexAny(text, "-+ "); cut >= 0 {
		text = text[:cut]
	}
	fields := strings.Split(text, ".")
	if len(fields) != 3 {
		return parts, false
	}
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}
