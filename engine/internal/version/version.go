// Package version holds the engine version the engine reports on /v1/health.
package version

// Engine is set when a release is built: -ldflags "-X github.com/Orthic-Labs/sellright/engine/internal/version.Engine=1.2.3".
var Engine = "0.1.0"
