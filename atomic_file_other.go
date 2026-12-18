//go:build !windows

package main

import "os"

func replaceAtomicFile(source, destination string) error { return os.Rename(source, destination) }
