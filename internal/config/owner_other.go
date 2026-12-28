//go:build !unix

package config

import "os"

func keepOwner(string, *os.File) error { return nil }

func makePrivate(string) {}
