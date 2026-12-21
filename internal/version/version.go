// Package version guarda la versión del runner; la fija el build con -ldflags "-X …/version.Version=…".
package version

// Version del runner (SemVer). Gantlog rechaza con 426 las anteriores a la mínima.
var Version = "0.1.0"

// Commit del build.
var Commit = "dev"
