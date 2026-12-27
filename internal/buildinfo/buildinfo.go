package buildinfo

// These variables are intended to be overridden at build time with -ldflags.
var (
	Version = "0.1.0-dev"
	Commit  = "unknown"
	Date    = "unknown"
)

const (
	AppName          = "wherare"
	ProtocolVersion  = 1
	MinClientVersion = "0.1.0"
)
