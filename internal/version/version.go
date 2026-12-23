package version

import "fmt"

var (
	Version   = "0.1.0-dev"
	Commit    = "local"
	BuildTime = "unknown"
)

func String() string {
	return fmt.Sprintf("axon %s (%s, built %s)", Version, Commit, BuildTime)
}
