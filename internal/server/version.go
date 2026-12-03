package server

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// MinVersion is the oldest release modhouse runs on (docs/DESIGN.md, "Support"; the list
// and the rule of updating it are in CONTRIBUTING.md).
const MinVersion = "25.5"

// Tested lists the releases (major.minor) of the CI matrix, of pull requests and of the
// nightly run; a test keeps it equal to the matrix.
var Tested = []string{"25.5", "25.8", "26.3", "26.8", "26.9", "26.10", "26.11"}

// Release returns the release (major.minor) of a version as version() prints it,
// e.g. "26.10" of "26.10.3.7".
func Release(version string) (int, int, error) {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("%w: %q", errVersion, version)
	}
	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	if errMajor != nil || errMinor != nil {
		return 0, 0, fmt.Errorf("%w: %q", errVersion, version)
	}

	return major, minor, nil
}

// errVersion is returned by Release for a version that is not major.minor[.…].
var errVersion = errcode.New("server_setup", "ClickHouse version is not major.minor")

// Older reports whether release a (major.minor) is older than release b.
func Older(a, b string) bool {
	am, an, errA := Release(a)
	bm, bn, errB := Release(b)
	if errA != nil || errB != nil {
		return false
	}

	return am < bm || am == bm && an < bn
}

// OtherMajor reports whether two versions have different major numbers (false when
// either cannot be read).
func OtherMajor(a, b string) bool {
	am, _, errA := Release(a)
	bm, _, errB := Release(b)

	return errA == nil && errB == nil && am != bm
}

// Unsupported returns a problem when the server is older than MinVersion or its version
// cannot be read.
func (i *Info) Unsupported() Problem {
	if _, _, err := Release(i.Version); err != nil {
		return Problem(err.Error())
	}
	if Older(i.Version, MinVersion) {
		return Problem(fmt.Sprintf("ClickHouse %s is not supported: the oldest supported release is %s",
			i.Version, MinVersion))
	}

	return ""
}

// Untested reports whether the release of the server is not in Tested (a supported but
// untested release, or one newer than the matrix).
func (i *Info) Untested() bool {
	major, minor, err := Release(i.Version)
	if err != nil {
		return true
	}

	return !slices.Contains(Tested, fmt.Sprintf("%d.%d", major, minor))
}
