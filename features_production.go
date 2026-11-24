//go:build production && !simulator

package main

// simulatorEnabled is false in release builds.
const simulatorEnabled = false
