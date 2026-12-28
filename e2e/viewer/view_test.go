package viewer

import (
	"fmt"
	"math"
	"testing"
	"time"

	"mirageglass/internal/testkit"
)

func expectZoom(t *testing.T, page *testkit.Page, level, factor string, frames ...string) {
	t.Helper()
	page.Locator("#zoom-level").ExpectText(level)
	for _, frame := range frames {
		if zoom := evaluatedOn[string](t, page.Locator(frame), "element => element.style.zoom"); zoom != factor {
			t.Fatalf("%s has the zoom %q, want %q", frame, zoom, factor)
		}
	}
}

func setMode(page *testkit.Page, mode string) {
	page.Locator(`#mode-switch button[data-mode="` + mode + `"]`).Click()
}

func TestViewZoomScalesOnlyTheDeck(t *testing.T) {
	app := start(t)
	deck := app.createDeck("Zoom Deck", "zoom-1")

	page := openPage(t, 1100, 800)
	app.openDeck(page, deck)
	page.Locator("#zoom-controls").ExpectVisible()
	page.Locator("#zoom-level").ExpectText("100%")
	for _, button := range []string{"#zoom-out", "#zoom-in"} {
		if attribute(t, page.Locator(button), "aria-label") == "" {
			t.Errorf("%s has no label", button)
		}
	}
	bar, rail := visibleBox(t, page.Locator("#bar")), visibleBox(t, page.Locator("#rail"))

	page.Locator("#zoom-in").Click()
	expectZoom(t, page, "110%", "1.1", "#frame-a")
	if after := visibleBox(t, page.Locator("#bar")); after.Height != bar.Height {
		t.Errorf("the bar was %+v and is %+v", bar, after)
	}
	if after := visibleBox(t, page.Locator("#rail")); after.Width != rail.Width || after.Height != rail.Height {
		t.Errorf("the rail was %+v and is %+v", rail, after)
	}

	page.Locator("#zoom-out").Click()
	page.Locator("#zoom-out").Click()
	expectZoom(t, page, "90%", "0.9", "#frame-a")
	page.Locator("#frame-a").ExpectAttributeMatches("src", "/v/"+deck+"/")
}

func TestViewZoomAppliesToBothPanes(t *testing.T) {
	app := start(t)
	deck := app.uploadDeck("Compare Zoom Deck", "zoom-compare-1",
		testkit.MakeZip(t, map[string]string{"index.html": document("v1")}))
	app.uploadVersion(deck, "zoom-compare-2", testkit.MakeZip(t, map[string]string{"index.html": document("v2")}))

	page := openPage(t, 1100, 800)
	app.openDeck(page, deck)
	page.Locator("#zoom-in").Click()
	page.Locator("#zoom-level").ExpectText("110%")

	setMode(page, "compare")
	page.Locator("#viewer").ExpectClass("compare")
	page.Locator("#compare-controls").ExpectVisible()
	expectZoom(t, page, "110%", "1.1", "#frame-a", "#frame-b")

	// The controls of the comparison still work.
	versionA, versionB := page.Locator("#version-a"), page.Locator("#version-b")
	beforeA, beforeB := versionA.InputValue(), versionB.InputValue()
	page.Locator("#swap").Click()
	if a, b := versionA.InputValue(), versionB.InputValue(); a != beforeB || b != beforeA {
		t.Errorf("the versions were %q and %q, and are %q and %q", beforeA, beforeB, a, b)
	}
	expectZoom(t, page, "110%", "1.1", "#frame-a", "#frame-b")
}

func TestViewZoomPersistsAcrossVersionScreenAndModeSwitches(t *testing.T) {
	app := start(t)
	deck := app.uploadDeck("Zoom Persist Deck", "zoom-persist-1", twoScreens(t, "one", "overview one", "details one"))
	app.uploadVersion(deck, "zoom-persist-2", twoScreens(t, "two", "overview two", "details two"))

	page := openPage(t, 1100, 800)
	app.openDeck(page, deck)
	page.Locator("#zoom-in").Click()
	page.Locator("#zoom-in").Click()
	page.Locator("#zoom-level").ExpectText("120%")

	page.Locator("#version-list .version-card.selectable").First().Click()
	expectZoom(t, page, "120%", "1.2", "#frame-a")

	page.Locator("#scope-switch").ExpectVisible()
	page.Locator(".screen-item").Nth(1).Click()
	expectZoom(t, page, "120%", "1.2", "#frame-a")

	setMode(page, "compare")
	page.Locator("#viewer").ExpectClass("compare")
	expectZoom(t, page, "120%", "1.2", "#frame-a", "#frame-b")
	setMode(page, "single")
	page.Locator("#viewer").ExpectNotClass("compare")
	page.Locator("#zoom-level").ExpectText("120%")
	page.Locator("#frame-a").ExpectAttributeMatches("src", "/v/"+deck+"/")
}

// --- panels ------------------------------------------------------------------

var panels = [3]struct{ id, toggle, close string }{
	{"#sidebar", "#sidebar-toggle", "#sidebar-close"},
	{"#rail", "#rail-toggle", "#rail-close"},
	{"#version-section", "#history-toggle", "#history-close"},
}

// createReadyDeck registers a deck and waits until its version can be shown.
func (a *app) createReadyDeck(key string) string {
	a.t.Helper()
	deck := a.createDeck("Panel controls", key)
	testkit.Eventually(a.t, 20*time.Second, "the deck is ready", func() bool {
		var versions struct{ Items []struct{ Status string } }
		a.expect(a.Do(a.t, "GET", "/api/v1/decks/"+deck+"/versions", testkit.Auth(), nil), 200, &versions)
		return len(versions.Items) > 0 && versions.Items[0].Status == "ready"
	})
	return deck
}

func openCard(t *testing.T, page *testkit.Page, deck string) {
	t.Helper()
	expectLibrary(t, page)
	page.Locator(`.lib-card[data-deck-id="` + deck + `"] .lib-card-name`).Click()
	page.Locator("#app").ExpectVisible()
}

// expectPanels checks which panels are hidden, and that the preview has all the
// space that the others leave.
func expectPanels(t *testing.T, page *testkit.Page, hidden [3]bool) {
	t.Helper()
	for index, panel := range panels {
		if hidden[index] {
			page.Locator(panel.id).ExpectHidden()
		} else {
			page.Locator(panel.id).ExpectVisible()
		}
		page.Locator(panel.toggle).ExpectVisible()
		page.Locator(panel.toggle).ExpectAttribute("aria-expanded", fmt.Sprint(!hidden[index]))
	}
	type sizes struct{ Preview, Expected, Page, Viewport float64 }
	size := evaluated[sizes](t, page, `() => {
		const width = id => document.getElementById(id).getBoundingClientRect().width;
		return {
			preview: width('stage'),
			expected: innerWidth - width('sidebar') - width('rail') - width('version-section'),
			page: document.documentElement.scrollWidth,
			viewport: innerWidth,
		};
	}`)
	if !near(size.Preview, size.Expected) || size.Page > size.Viewport {
		t.Fatalf("with hidden panels %v the sizes are %+v", hidden, size)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) <= 1 }

func expectNoErrors(t *testing.T, page *testkit.Page) {
	t.Helper()
	if errors := page.Errors(); len(errors) > 0 {
		t.Errorf("script errors %q", errors)
	}
}

func TestViewPanelsHideIndependentlyRestoreAndSurviveReload(t *testing.T) {
	app := start(t)
	deck := app.createReadyDeck("panel-desktop")
	page := openPage(t, 1440, 900)
	app.openDeck(page, deck)
	frame := page.Locator("#frame-a")
	frame.ExpectAttributeMatches("src", "/v1/")
	shown, allHidden := [3]bool{}, [3]bool{true, true, true}
	expectPanels(t, page, shown)
	page.Capture("panels-expanded")

	// The preview must neither reload nor change with the panels.
	frame.Evaluate("frame => { frame.contentWindow.panelProbe = 'still-open'; }", nil)
	address := attribute(t, frame, "src")
	previous := shown
	for combination := range 8 {
		hidden := [3]bool{combination&4 != 0, combination&2 != 0, combination&1 != 0}
		for index, panel := range panels {
			if hidden[index] != previous[index] {
				page.Locator(panel.toggle).Click()
			}
		}
		expectPanels(t, page, hidden)
		if now := attribute(t, frame, "src"); now != address {
			t.Fatalf("the preview moved from %s to %s", address, now)
		}
		if probe := evaluatedOn[string](t, frame, "frame => frame.contentWindow.panelProbe"); probe != "still-open" {
			t.Fatalf("the preview was loaded again: %q", probe)
		}
		previous = hidden
	}
	page.Capture("panels-hidden")
	page.Reload()
	expectPanels(t, page, allHidden)

	// Every panel can be closed from inside, and there is a way back.
	for index, panel := range panels {
		page.Locator(panel.toggle).Click()
		hidden := allHidden
		hidden[index] = false
		expectPanels(t, page, hidden)
		page.Locator(panel.close).Click()
		expectPanels(t, page, allHidden)
		page.Locator(panel.toggle).ExpectFocused()
	}

	// A visit to the library does not bring the panels back.
	page.Locator("#to-library").Click()
	page.Locator("#library").ExpectVisible()
	page.Locator("#sidebar").ExpectHidden()
	openCard(t, page, deck)
	expectPanels(t, page, allHidden)

	for _, panel := range panels {
		page.Locator(panel.toggle).Click()
	}
	page.Reload()
	expectPanels(t, page, shown)
	for _, width := range []int64{1024, 768} {
		resize(t, page, width, 900)
		expectPanels(t, page, shown)
		for _, panel := range panels {
			for _, control := range []string{panel.toggle, panel.close} {
				if box := visibleBox(t, page.Locator(control)); box.X < 0 || box.X+box.Width > float64(width) {
					t.Errorf("at the width %d, %s is at %+v", width, control, box)
				}
			}
		}
	}
	expectNoErrors(t, page)
}

func TestViewMobileDrawerDoesNotOverwriteDesktopPanelChoices(t *testing.T) {
	app := start(t)
	deck := app.createReadyDeck("panel-mobile")
	page := openPage(t, 1440, 900)
	app.openDeck(page, deck)
	page.Locator("#rail-close").Click()
	page.Locator("#history-close").Click()
	sidebar, menu, shade := page.Locator("#sidebar"), page.Locator("#mobile-menu"), page.Locator("#mobile-shade")

	for _, sidebarHidden := range []bool{false, true} {
		if sidebarHidden {
			page.Locator("#sidebar-close").Click()
		}
		resize(t, page, 390, 844)
		sidebar.ExpectHidden()
		menu.ExpectVisible()
		menu.ExpectAttribute("aria-expanded", "false")

		for _, closeBy := range []string{"button", "escape", "shade", "navigate"} {
			menu.Click()
			sidebar.ExpectVisible()
			menu.ExpectAttribute("aria-expanded", "true")
			shade.ExpectVisible()
			switch closeBy {
			case "button":
				page.Locator("#sidebar-close").Click()
				menu.ExpectFocused()
			case "escape":
				page.Locator("#sidebar-close").Press("Escape")
				menu.ExpectFocused()
			case "shade":
				shade.ClickAt(350, 400)
			case "navigate":
				page.Locator("#nav-all").Click()
				page.Locator("#library").ExpectVisible()
			}
			sidebar.ExpectHidden()
			shade.ExpectHidden()
			menu.ExpectAttribute("aria-expanded", "false")
		}

		openCard(t, page, deck)
		page.Locator("#history-toggle").Click()
		page.Locator("#version-section").ExpectVisible()
		page.Locator("#history-close").Click()
		page.Locator("#version-section").ExpectHidden()
		page.Locator("#rail-toggle").Click()
		page.Locator("#rail").ExpectVisible()
		page.Locator("#rail-close").Click()
		page.Locator("#rail").ExpectHidden()
		page.Reload()
		sidebar.ExpectHidden()
		page.Locator("#rail").ExpectHidden()
		page.Locator("#version-section").ExpectHidden()
		resize(t, page, 1440, 900)
		expectPanels(t, page, [3]bool{sidebarHidden, true, true})
	}
}

// --- maximized preview ---------------------------------------------------------

const (
	isMaximized  = "element => element.classList.contains('browser-maximized')"
	isFullscreen = "Boolean(document.fullscreenElement)"
)

// expectFilled checks that the preview fills the tab, without the fullscreen
// mode of the browser.
func expectFilled(t *testing.T, page *testkit.Page, width, height float64) {
	t.Helper()
	if evaluated[bool](t, page, isFullscreen) {
		t.Error("the browser is in fullscreen mode")
	}
	box := visibleBox(t, page.Locator("#stage"))
	if !near(box.X, 0) || !near(box.Y, 0) || !near(box.Width, width) || !near(box.Height, height) {
		t.Errorf("the preview is at %+v, want the whole %vx%v", box, width, height)
	}
}

func TestViewMaximizedPreviewKeepsTheTabThePreviewAndThePanels(t *testing.T) {
	app := start(t)
	deck := app.createReadyDeck("tab-preview-maximize")
	page := openPage(t, 1440, 900)
	app.openDeck(page, deck)
	frame, stage, button := page.Locator("#frame-a"), page.Locator("#stage"), page.Locator("#fullscreen")
	frame.ExpectAttributeMatches("src", "/v1/")
	address := attribute(t, frame, "src")
	frame.Evaluate("element => { element.contentWindow.previewProbe = 'preserved'; }", nil)
	expectSamePreview := func() {
		t.Helper()
		if now := attribute(t, frame, "src"); now != address {
			t.Errorf("the preview moved from %s to %s", address, now)
		}
		if probe := evaluatedOn[string](t, frame, "element => element.contentWindow.previewProbe"); probe != "preserved" {
			t.Errorf("the preview was loaded again: %q", probe)
		}
	}
	original := visibleBox(t, stage)
	visible := [3]bool{}
	for index, panel := range panels {
		visible[index] = page.Locator(panel.id).IsVisible()
	}
	// The fullscreen mode of the browser is an error even where it is allowed.
	page.Evaluate(`() => {
		document.querySelector('#stage').requestFullscreen = () => {
			throw Error('Browser fullscreen must not be requested');
		};
		document.exitFullscreen = () => {
			throw Error('Browser fullscreen must not be exited');
		};
	}`, nil)

	button.Click()
	stage.ExpectAttributeMatches("class", "browser-maximized")
	button.ExpectAttribute("aria-pressed", "true")
	button.ExpectAttribute("aria-label", evaluated[string](t, page, "window.MG_STRINGS.restorePreview"))
	expectFilled(t, page, 1440, 900)
	expectSamePreview()
	page.Capture("tab-preview-maximized")

	// The same button leads back.
	button.Click()
	button.ExpectAttribute("aria-pressed", "false")
	button.ExpectAttribute("aria-label", evaluated[string](t, page, "window.MG_STRINGS.maximizePreview"))
	if evaluatedOn[bool](t, stage, isMaximized) {
		t.Error("the preview is still maximized")
	}
	restored := visibleBox(t, stage)
	if !near(restored.X, original.X) || !near(restored.Width, original.Width) || !near(restored.Height, original.Height) {
		t.Errorf("the preview was at %+v and is at %+v", original, restored)
	}
	for index, panel := range panels {
		if now := page.Locator(panel.id).IsVisible(); now != visible[index] {
			t.Errorf("%s visible: %v, before %v", panel.id, now, visible[index])
		}
	}
	expectSamePreview()

	button.Click()
	page.Press("Escape")
	button.ExpectAttribute("aria-pressed", "false")
	if box := visibleBox(t, stage); box.Width != restored.Width {
		t.Errorf("after Escape the preview is at %+v, want %+v", box, restored)
	}

	// Leaving for the library must not leave the preview on top of it.
	button.Click()
	page.Evaluate("() => { location.hash = ''; }", nil)
	page.Locator("#library").ExpectVisible()
	if evaluatedOn[bool](t, stage, isMaximized) {
		t.Error("the preview covers the library")
	}
	openCard(t, page, deck)
	button.ExpectAttribute("aria-pressed", "false")
	expectNoErrors(t, page)
}

func TestViewMaximizedPreviewRestoresTheNarrowViewer(t *testing.T) {
	app := start(t)
	deck := app.createReadyDeck("tab-preview-narrow")
	page := openPage(t, 390, 844)
	app.openDeck(page, deck)
	button := page.Locator("#fullscreen")
	button.Click()
	button.ExpectAttribute("aria-pressed", "true")
	expectFilled(t, page, 390, 844)
	button.Click()
	button.ExpectAttribute("aria-pressed", "false")
	page.Locator("#mobile-menu").ExpectVisible()
	page.Reload()
	button.ExpectAttribute("aria-pressed", "false")
}
