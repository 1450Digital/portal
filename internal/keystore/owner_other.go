//go:build !unix

package keystore

import "io/fs"

func checkOwner(string, fs.FileInfo) error { return nil }
