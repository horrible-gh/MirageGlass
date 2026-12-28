// MirageGlass is a self-hosted viewer and version manager for HTML decks.
package main

import (
	"os"

	"mirageglass/internal/cli"
)

func main() {
	os.Exit(cli.Main(assets))
}
