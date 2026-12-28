// Package thumb captures the first screen of a deck with an installed browser.
package thumb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/chromedp"

	"mirageglass/internal/config"
)

// stepLimit bounds the parts of a capture that the configured time limit does
// not cover: starting the browser, and everything after the page is loaded.
const stepLimit = 30 * time.Second

// Capture writes a PNG of the HTML file and reports whether it succeeded. A
// failure does not affect the registration. No browser process is left when
// Capture returns.
func Capture(htmlPath, pngPath string, settings *config.Settings) bool {
	executable, ok := FindBrowser(settings)
	return capture(executable, ok, htmlPath, pngPath, settings)
}

func capture(executable string, ok bool, htmlPath, pngPath string, settings *config.Settings) bool {
	if !ok {
		log.Print("Chrome, Chromium or Edge not found - continuing without a thumbnail.")
		return false
	}
	image, err := shoot(executable, htmlPath, settings)
	if err == nil {
		err = save(pngPath, image)
	}
	if err != nil {
		log.Printf("Thumbnail capture failed (%s): %v", htmlPath, err)
		return false
	}
	return true
}

func save(path string, image []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	if err := os.WriteFile(path, image, 0o666); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

func shoot(executable, htmlPath string, settings *config.Settings) ([]byte, error) {
	address, err := fileURL(htmlPath)
	if err != nil {
		return nil, err
	}

	// Canceling the allocator ends the browser and waits until it is gone.
	allocator, closeBrowser := chromedp.NewExecAllocator(context.Background(), LaunchOptions(executable)...)
	defer closeBrowser()
	var tab context.Context
	tab, closeTab := chromedp.NewContext(allocator, chromedp.WithListener(func(event any) {
		DismissDialog(tab, event)
	}))
	defer closeTab()

	// The browser lives as long as the context of the first command, so that
	// one must not carry a deadline.
	watchdog := time.AfterFunc(stepLimit, closeBrowser)
	err = chromedp.Do(tab,
		chromedp.EmulateViewport(settings.CaptureWidth, settings.CaptureHeight),
		DefaultMedia(),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.CallBrowser(ctx, browser.SetDownloadBehavior,
				browser.SetDownloadBehaviorParams{Behavior: browser.SetDownloadBehaviorBehaviorDeny})
			return err
		}),
	)
	if !watchdog.Stop() && err == nil {
		err = context.DeadlineExceeded
	}
	if err != nil {
		return nil, fmt.Errorf("start %s: %w", executable, err)
	}

	loading, cancel := loadContext(tab, settings.CaptureTimeoutMS)
	defer cancel()
	if err := chromedp.Do(loading, Quiet(chromedp.Navigate(address))); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("the page did not finish loading within %d ms", settings.CaptureTimeoutMS)
		}
		return nil, err
	}

	finishing, cancel := context.WithTimeout(tab, stepLimit)
	defer cancel()
	// Scrolling to the end once makes the deck load what it loads lazily.
	err = chromedp.Do(finishing,
		chromedp.Evaluate[chromedp.Void](`document.fonts && document.fonts.ready.then(() => true)`, chromedp.EvalAwaitPromise),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, document.body.scrollHeight)`),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 0)`),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](hideCaret),
	)
	if err != nil {
		return nil, err
	}
	return chromedp.Run(finishing, chromedp.CaptureScreenshot())
}

// hideCaret keeps a blinking text cursor out of the picture.
const hideCaret = `(() => {
	const style = document.createElement('style');
	style.textContent = 'input, textarea, [contenteditable] { caret-color: transparent !important; }';
	document.documentElement.append(style);
})()`

// loadContext applies the configured time limit. Zero means no limit.
func loadContext(parent context.Context, milliseconds int64) (context.Context, context.CancelFunc) {
	if milliseconds == 0 {
		return context.WithCancel(parent)
	}
	// The cap keeps the multiplication from overflowing.
	limit := min(milliseconds, int64(24*time.Hour/time.Millisecond))
	return context.WithTimeout(parent, time.Duration(limit)*time.Millisecond)
}

// fileURL returns the file: address of a path.
func fileURL(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	address := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}
	if share, ok := strings.CutPrefix(address.Path, "//"); ok {
		// \\server\share\deck
		host, rest, _ := strings.Cut(share, "/")
		address.Host, address.Path = host, "/"+rest
	} else if !strings.HasPrefix(address.Path, "/") {
		// C:\deck
		address.Path = "/" + address.Path
	}
	return address.String(), nil
}
