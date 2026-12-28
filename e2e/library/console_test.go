package library

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"

	"mirageglass/internal/testkit"
)

// --- dropping something on itself -------------------------------------------------

// dropOnItself drags an element onto itself and returns after the page has
// handled the drop and any request that it caused has been recorded.
func (c *console) dropOnItself(item *testkit.Locator) {
	c.t.Helper()
	c.Evaluate(`() => {
		window.dragEvents = [];
		for (const type of ['drop', 'dragend']) {
			document.addEventListener(type, () => { window.dragEvents.push(type); }, true);
		}
	}`, nil)
	item.DragTo(item)
	waitEqual(c.t, "drag events", []string{"drop", "dragend"}, func() []string {
		var events []string
		c.Evaluate("window.dragEvents", &events)
		return events
	})
	// The console sends a move while it handles the drop. Requests are recorded
	// in order, so a later one shows that there is nothing left to wait for.
	c.ExpectResponse(func(response *testkit.PageResponse) bool {
		return strings.HasSuffix(response.URL, "/healthz")
	}, func() { c.Evaluate("fetch('/healthz').then(response => response.status)", nil) })
}

func TestConsoleDeckSelfDropIsNoop(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	target := s.createGroup("Self Drop Group")
	order := []string{}
	for index, name := range []string{"Deck A", "Deck B", "Deck C"} {
		created := s.createDeck(name, "self-"+name)
		s.moveDeck(created.ID, target.ID, index)
		order = append(order, created.ID)
	}

	c := openConsole(t, s, size(1100, 800))
	c.chooseScope(target.ID)
	equal(t, "the order before", s.section(target.ID), order)

	c.dropOnItself(c.card(order[1]))
	equal(t, "requests to move something", c.moves(), 0)
	equal(t, "the order on the server", s.section(target.ID), order)
	equal(t, "the order on the page", c.shownSection(target.ID), order)
}

func TestConsoleGroupSelfDropIsNoop(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	s.createGroup("Group One")
	second := s.createGroup("Group Two")
	s.createGroup("Group Three")
	// New groups go to the front, so read the order instead of assuming it.
	order := s.groupIDs()
	if !slices.Contains(order, second.ID) {
		t.Fatalf("the groups %q lack %s", order, second.ID)
	}

	c := openConsole(t, s, size(1100, 800))
	c.dropOnItself(c.project(second.ID))
	equal(t, "requests to move something", c.moves(), 0)
	equal(t, "the order on the server", s.groupIDs(), order)
	equal(t, "the order on the page", c.projectIDs(), order)
}

// --- console session --------------------------------------------------------------

func hasSession(c *console) bool {
	for _, cookie := range c.Context().Cookies() {
		if cookie.Name == "mirageglass_console" {
			return true
		}
	}
	return false
}

// submitGroup enters a new group in the dialog and returns how many responses
// the page had received before.
func (c *console) submitGroup(name string) int {
	c.t.Helper()
	seen := len(c.Responses())
	c.Locator("#lib-new-group").Click()
	c.Locator("#dialog-input").Fill(name)
	c.Locator("#dialog-confirm").Click()
	return seen
}

// expectOneRetry checks that creating the group was tried twice with these
// results, and that the session was renewed once in between.
func (c *console) expectOneRetry(seen int, statuses ...int) {
	c.t.Helper()
	created, renewed := []int{}, []int{}
	for _, response := range c.Responses()[seen:] {
		switch {
		case response.Request.Method == http.MethodPost && strings.HasSuffix(response.URL, "/api/v1/groups"):
			created = append(created, response.Status)
		case response.Request.Method == http.MethodGet && response.URL == c.server.url()+"/":
			renewed = append(renewed, response.Status)
		}
	}
	equal(c.t, "attempts to create the group", created, statuses)
	equal(c.t, "attempts to renew the session", len(renewed), 1)
}

func (s *server) groupsNamed(name string) int {
	s.t.Helper()
	count := 0
	for _, item := range s.library().Groups {
		if item.Name == name {
			count++
		}
	}
	return count
}

func TestConsoleSessionIsRenewedWithOneRetry(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	c := openConsole(t, s, testkit.ContextOptions{})
	if !hasSession(c) {
		t.Fatal("the first load issued no session cookie")
	}

	// For the server a missing cookie is the same as an expired session.
	c.Context().ClearCookies()
	c.Evaluate("window.notReloaded = true;", nil)

	seen := c.submitGroup("Retry Group")
	c.Locator("#project-nav .project-item").HasText("Retry Group").ExpectVisible()
	c.expectOneRetry(seen, http.StatusUnauthorized, http.StatusCreated)

	var notReloaded bool
	c.Evaluate("window.notReloaded === true", &notReloaded)
	equal(t, "the page was kept", notReloaded, true)
	equal(t, "groups created", s.groupsNamed("Retry Group"), 1)
	c.expectNoTrouble()
}

func TestConsoleSessionFailureEndsInDialog(t *testing.T) {
	t.Parallel()
	// Without console writes the server never issues a session.
	s := startServer(t, map[string]string{"MIRAGEGLASS_CONSOLE_WRITE": "false"})
	c := openConsole(t, s, testkit.ContextOptions{})
	if hasSession(c) {
		t.Fatal("a session cookie was issued")
	}

	seen := c.submitGroup("Should Not Persist")
	c.Locator("#dialog-title").ExpectNotEmpty()
	c.Locator("#dialog-body").ExpectNotEmpty()
	c.expectOneRetry(seen, http.StatusUnauthorized, http.StatusUnauthorized)

	c.Locator("#dialog-confirm").Click()
	equal(t, "groups created", s.groupsNamed("Should Not Persist"), 0)
	c.expectNoTrouble()
}

// The retry exists only in the page. A client with the operation token needs
// neither a cookie nor a second attempt.
func TestConsoleRetryLeavesOperationTokenAlone(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	s.createGroup("Operation Token Group")
	equal(t, "groups created", s.groupsNamed("Operation Token Group"), 1)
}

// --- zoom of the library ------------------------------------------------------------

func TestConsoleZoomScalesDashboardContent(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	target := s.createGroup("Group A")
	s.moveDeck(s.createDeck("A1", "zoom-basic").ID, target.ID, 0)

	c := openConsole(t, s, size(1100, 800))
	level := c.Locator("#lib-zoom-level")

	// Only the content is zoomed, never the header with the controls.
	c.Locator("#lib-zoom-controls").ExpectVisible()
	level.ExpectText("100%")
	c.expectAttributeSet("#lib-zoom-out", "aria-label")
	c.expectAttributeSet("#lib-zoom-in", "aria-label")
	equal(t, "the zoom at first", c.zoom("#lib-scroll"), "1")

	c.Locator("#lib-zoom-in").Click()
	level.ExpectText("110%")
	equal(t, "the zoom after a step", c.zoom("#lib-scroll"), "1.1")
	if header := c.zoom("#lib-bar"); header != "" && header != "normal" {
		t.Fatalf("the header has the zoom %q", header)
	}

	// The zoom survives searching and changing the project.
	c.Locator("#lib-search").Fill("A1")
	level.ExpectText("110%")
	c.Locator("#lib-search").Fill("")
	c.chooseScope(target.ID)
	level.ExpectText("110%")
	c.Locator("#nav-all").Click()

	c.Locator("#lib-zoom-out").Click()
	level.ExpectText("100%")
	equal(t, "the zoom after going back", c.zoom("#lib-scroll"), "1")
}

func TestConsoleZoomKeepsInteractionsCorrect(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	target := s.createGroup("Group A")
	first, second := s.createDeck("A1", "zoom-first"), s.createDeck("A2", "zoom-second")
	s.moveDeck(first.ID, target.ID, 0)
	s.moveDeck(second.ID, target.ID, 1)

	c := openConsole(t, s, size(1100, 800))
	c.Locator("#lib-zoom-in").Click()
	c.Locator("#lib-zoom-in").Click()
	c.Locator("#lib-zoom-level").ExpectText("120%")

	c.Locator("#lib-search").Fill("A2")
	c.card(second.ID).ExpectVisible()
	c.card(first.ID).ExpectCount(0)
	c.Locator("#lib-search").Fill("")

	c.chooseScope(target.ID)
	c.card(first.ID).ExpectVisible()
	c.card(second.ID).ExpectVisible()

	c.card(first.ID).Locator(".lib-kebab").Click()
	c.menuAction("rename").Click()
	c.Locator("#dialog-overlay").ExpectVisible()
	c.Locator("#dialog-cancel").Click()

	// The drop lands where the pointer is.
	c.card(second.ID).DragToAt(c.card(first.ID), 20, 3)
	c.expectSection(target.ID, []string{second.ID, first.ID})

	// The console ignores clicks for a moment after a drag. This is about a
	// click of its own, so let that moment pass.
	c.WaitForFunction("() => Date.now() >= suppressDeckClickUntil")
	c.card(first.ID).Click()
	c.Locator("#app").ExpectVisible()
	c.Locator("#bar .title").ExpectText("A1")
}

func TestConsoleAndViewerZoomAreIndependent(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	created := s.createDeck("Indep Deck", "zoom-independent")

	c := openConsole(t, s, size(1100, 800))
	c.Locator("#lib-zoom-in").Click()
	c.Locator("#lib-zoom-in").Click()
	c.Locator("#lib-zoom-level").ExpectText("120%")

	c.card(created.ID).Click()
	c.Locator("#app").ExpectVisible()
	c.Locator("#zoom-level").ExpectText("100%")
	for range 3 {
		c.Locator("#zoom-in").Click()
	}
	c.Locator("#zoom-level").ExpectText("130%")

	c.Locator("#to-library").Click()
	c.Locator("#library").ExpectVisible()
	c.Locator("#lib-zoom-level").ExpectText("120%")
	equal(t, "the zoom of the library", c.zoom("#lib-scroll"), "1.2")
}

func TestConsoleZoomControlsSitAtFarRight(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	s.createDeck("Right Edge Deck", "zoom-right-edge")

	c := openConsole(t, s, size(1280, 800))
	gap := func() float64 {
		t.Helper()
		bar, controls := c.Locator("#lib-bar").BoundingBox(), c.Locator("#lib-zoom-controls").BoundingBox()
		return bar.X + bar.Width - controls.X - controls.Width
	}
	initial := gap()
	if initial < 0 || initial > 48 {
		t.Fatalf("the controls are %v pixels from the right edge", initial)
	}
	expectSameGap := func(when string) {
		t.Helper()
		if now := gap(); math.Abs(now-initial) > 1 {
			t.Fatalf("%s the gap is %v, not %v", when, now, initial)
		}
	}

	c.Locator("#lib-zoom-in").Click()
	c.Locator("#lib-zoom-in").Click()
	c.Locator("#lib-zoom-level").ExpectText("120%")
	expectSameGap("at 120%")
	c.Locator("#lib-search").Fill("Right Edge")
	expectSameGap("while searching")
}

// --- sidebar ------------------------------------------------------------------------

func TestConsoleUngroupedSitsBelowProjects(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	created := s.createGroup("One project")
	s.createDeck("Unclassified", "ungrouped-position")

	c := openConsole(t, s, size(1280, 900))
	c.project(created.ID).ExpectVisible()
	entry := c.Locator("#nav-ungrouped")
	entry.ExpectVisible()
	projects, box := c.Locator("#project-nav").BoundingBox(), entry.BoundingBox()
	if distance := box.Y - projects.Y - projects.Height; distance < 0 || distance > 32 {
		t.Fatalf("Ungrouped is %v pixels below the projects", distance)
	}
	c.Locator("#project-nav #nav-ungrouped").ExpectCount(0)
	if id, _ := entry.Attribute("data-group-id"); id != "" {
		t.Fatalf("Ungrouped has the group ID %q", id)
	}
}
