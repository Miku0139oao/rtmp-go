package main

// Build metadata, overridden at link time with:
//
//	-ldflags "-X main.version=v1.2.3 -X main.commit=<sha> -X main.buildTime=<RFC3339>"
var (
	version   = "dev"
	commit    = "unknown"
	buildTime = "unknown"
)
