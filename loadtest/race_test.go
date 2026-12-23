//go:build race

package main

// go-sdk v0.0.5 clears its peer connection in Disconnect without the lock its
// state callback reads it under, which the race detector rightly reports.
const raceDetector = true
