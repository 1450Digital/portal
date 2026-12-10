//go:build !unix

package home

import "os"

// Windows is not a supported target yet; locking is a no-op there.
func tryLock(*os.File) (bool, error) { return true, nil }

func unlock(*os.File) {}
