// Package thumb captures the first screen of a deck with an installed browser.
package thumb

import (
	_ "github.com/chromedp/chromedp"

	"mirageglass/internal/config"
)

// Capture writes a PNG of the HTML file and reports whether it succeeded. A
// failure does not affect the registration.
func Capture(htmlPath, pngPath string, settings *config.Settings) bool { return false }

// FindBrowser returns the browser used for captures, or false if none is
// installed.
func FindBrowser(settings *config.Settings) (string, bool) { return "", false }
