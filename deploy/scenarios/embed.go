// Package scenarios holds the demo scenarios ops-api steps through (spec
// 7.1): one folder per scenario with a scenario.yaml and the manifests its
// steps apply, embedded at build time.
package scenarios

import "embed"

// FS holds every scenario folder: each <name>/scenario.yaml and the
// manifests next to it.
//
//go:embed */scenario.yaml */*.yaml
var FS embed.FS
