package mksimple

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var rawVersion string

// Version is the application version embedded from the root VERSION file.
var Version = strings.TrimSpace(rawVersion)
