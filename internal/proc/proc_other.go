//go:build !unix

package proc

import "context"

// Alive cannot check other processes here, so it reports every pid alive.
func Alive(int) bool { return true }

// LockFile is a no-op here: concurrent katso processes can lose an update.
func LockFile(context.Context, string) (func(), error) { return func() {}, nil }
