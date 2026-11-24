//go:build simulator

package main

// simulatorEnabled is forced on for development/test builds that also need the
// embedded production frontend (for example a server-mode UI smoke test).
const simulatorEnabled = true
