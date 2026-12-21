// Package version names this build of sabha.
package version

import "runtime"

// Version is the release this source is heading for. Release builds set it from
// the tag. It stays a plain semantic version because Sabha refuses a connector
// whose version it can't compare against its minimum.
var Version = "0.1.0"

// UserAgent is how sabha introduces itself to a workspace.
func UserAgent() string {
	return "sabha/" + Version + " (" + runtime.GOOS + "; " + runtime.GOARCH + ")"
}
