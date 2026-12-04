package buildinfo

// Version and BuildTime are injected at build time via -ldflags -X.
var (
	Version   = "dev"
	BuildTime = "local"
)
