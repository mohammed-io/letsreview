//go:build !unix

package store

import "os"

// flockExclusive is a stub on platforms without flock(2). letsreview's
// release targets are darwin and linux, so other platforms skip the
// single-owner lock (best-effort there) instead of refusing to open the
// database at all.
func flockExclusive(f *os.File) error { return nil }

// flockRelease mirrors the stub above; nothing to release.
func flockRelease(f *os.File) error { return nil }
