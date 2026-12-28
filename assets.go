package main

import "embed"

// assets holds the console and the SQL files at their repository paths, so the
// executable needs no other file at run time.
//
//go:embed web internal/db/sql
var assets embed.FS
