package thumb

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// quietPeriod is how long the network must be idle before a page counts as
// loaded.
const quietPeriod = 500 * time.Millisecond

// LaunchOptions returns the options that start the browser headless and
// without anything that would make the pictures differ between machines.
func LaunchOptions(executable string) []chromedp.ExecAllocatorOption {
	options := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	options = append(options,
		chromedp.ExecPath(executable),
		chromedp.StartTimeout(stepLimit),
		// The sandbox is not available in containers or to root.
		chromedp.NoSandbox,
		chromedp.Flag("enable-features", "CDPScreenshotNewSurface"),
		chromedp.Flag("disable-features", strings.Join([]string{
			"AutoDeElevate",
			"AvoidUnnecessaryBeforeUnloadCheckSync",
			"BoundaryEventDispatchTracksNodeRemoval",
			"DestroyProfileOnBrowserClose",
			"DialMediaRouteProvider",
			"GlobalMediaControls",
			"HttpsUpgrades",
			"LensOverlay",
			"MediaRouter",
			"OptimizationHints",
			"PaintHolding",
			"RenderDocument",
			"ThirdPartyStoragePartitioning",
			"Translate",
			"msEdgeUpdateLaunchServicesPreferredVersion",
			"msForceBrowserSignIn",
		}, ",")),
		// A mouse that can hover, as on a desktop.
		chromedp.Flag("blink-settings",
			"primaryHoverType=2,availableHoverTypes=2,primaryPointerType=4,availablePointerTypes=4"),
	)
	for _, name := range []string{
		"allow-pre-commit-input",
		"disable-back-forward-cache",
		"disable-component-extensions-with-background-pages",
		"disable-component-update",
		"disable-field-trial-config",
		"disable-infobars",
		"disable-search-engine-choice-screen",
		"edge-skip-compat-layer-relaunch",
		"enable-unsafe-swiftshader",
		"no-service-autorun",
	} {
		options = append(options, chromedp.Flag(name, true))
	}
	return options
}

// DefaultMedia fixes the media features that a page can ask for, so that they
// do not follow the settings of the machine.
func DefaultMedia() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		_, err := cdp.Call(ctx, target, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{
				{Name: "prefers-color-scheme", Value: "light"},
				{Name: "prefers-reduced-motion", Value: "no-preference"},
				{Name: "forced-colors", Value: "none"},
				{Name: "prefers-contrast", Value: "no-preference"},
			},
		})
		return err
	})
}

// DismissDialog closes a dialog that the page opened, because an open dialog
// stops the page. Leaving the page is allowed; everything else is declined. It
// is meant for the listener of the tab and ignores all other events.
func DismissDialog(tab context.Context, event any) {
	if dialog, ok := event.(*page.EventJavascriptDialogOpening); ok {
		// A listener must not wait for the browser.
		go chromedp.Call(tab, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{
			Accept: dialog.Type == page.DialogTypeBeforeunload,
		})
	}
}

// Quiet runs an action that loads a page, then waits until no request has been
// in progress for a moment.
func Quiet(action chromedp.Action[chromedp.Void]) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, target *chromedp.Target) error {
		listening, stop := context.WithCancel(ctx)
		defer stop()
		traffic := &traffic{pending: map[network.RequestID]cdp.LoaderID{}, since: time.Now()}
		if err := chromedp.Listen(listening, traffic.record); err != nil {
			return err
		}
		if _, err := action(ctx, target); err != nil {
			return err
		}
		traffic.restart()
		for {
			remaining := traffic.remaining()
			if remaining <= 0 {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(remaining):
			}
		}
	})
}

// traffic follows the requests of a tab.
type traffic struct {
	mutex   sync.Mutex
	pending map[network.RequestID]cdp.LoaderID
	// since is when the last request ended.
	since time.Time
}

func (t *traffic) record(event any) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	switch event := event.(type) {
	case *network.EventRequestWillBeSent:
		t.pending[event.RequestID] = event.LoaderID
	case *network.EventLoadingFinished:
		t.end(event.RequestID)
	case *network.EventLoadingFailed:
		t.end(event.RequestID)
	case *page.EventFrameNavigated:
		if event.Frame.ParentID != "" {
			return
		}
		// The requests of the previous page no longer matter.
		for id, loader := range t.pending {
			if loader != event.Frame.LoaderID {
				t.end(id)
			}
		}
	}
}

func (t *traffic) end(id network.RequestID) {
	if _, ok := t.pending[id]; ok {
		delete(t.pending, id)
		t.since = time.Now()
	}
}

// restart begins a new quiet period.
func (t *traffic) restart() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.since = time.Now()
}

// remaining returns how long to wait before looking again, or zero when the
// network has been quiet for long enough.
func (t *traffic) remaining() time.Duration {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if len(t.pending) > 0 {
		return 20 * time.Millisecond
	}
	return quietPeriod - time.Since(t.since)
}
