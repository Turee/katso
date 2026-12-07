//go:build !unix

package hc

import "context"

// processAlive cannot check other processes here, so it never calls a
// label stale.
func processAlive(int) bool { return true }

// lockFile is a no-op here: concurrent katso processes in one terminal can
// lose an entry.
func lockFile(context.Context, string) (func(), error) { return func() {}, nil }
