//go:build !unix

package hc

// processAlive cannot check other processes here, so it never calls a
// label stale.
func processAlive(int) bool { return true }
