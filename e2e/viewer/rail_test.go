package viewer

import (
	"net/http"
	"slices"
	"testing"

	"mirageglass/internal/testkit"
)

func TestRailShowsOnlyTheCurrentGroup(t *testing.T) {
	app := start(t)
	groupA, groupB := app.createGroup("Group A"), app.createGroup("Group B")
	a1 := app.createDeck("A1", "rail-a1")
	a2 := app.createDeck("A2", "rail-a2")
	a3 := app.createDeck("A3", "rail-a3")
	b1 := app.createDeck("B1", "rail-b1")
	b2 := app.createDeck("B2", "rail-b2")
	u1 := app.createDeck("U1", "rail-u1")
	u2 := app.createDeck("U2", "rail-u2")
	app.arrange(groupA, a1, a2, a3)
	app.arrange(groupB, b1, b2)
	app.arrange(nil, u1, u2)

	page := openPage(t, 1100, 800)
	page.Goto(app.URL + "/")
	expectLibrary(t, page)
	card := func(deck string) *testkit.Locator {
		return page.Locator(`#lib-groups .lib-card[data-deck-id="` + deck + `"]`)
	}

	card(a2).Click()
	page.Locator("#app").ExpectVisible()
	expectTitle(t, page, "A2")
	expectRailDecks(t, page, a1, a2, a3)
	// The rail is drawn again until the preview is there.
	expectPreview(t, page, a2, "A2")

	// Another deck of the rail keeps the group.
	railDeck(page, a3).Click()
	expectTitle(t, page, "A3")
	expectRailDecks(t, page, a1, a2, a3)

	page.Locator("#to-library").Click()
	expectLibrary(t, page)

	// A deck without a group only sees other decks without one.
	card(u1).Click()
	expectTitle(t, page, "U1")
	expectRailDecks(t, page, u1, u2)
}

func TestRailShowsOnlyTheGroupOfADeckOpenedByAddress(t *testing.T) {
	app := start(t)
	groupA, groupB := app.createGroup("Group A"), app.createGroup("Group B")
	a1 := app.createDeck("A1", "direct-a1")
	a2 := app.createDeck("A2", "direct-a2")
	b1 := app.createDeck("B1", "direct-b1")
	b2 := app.createDeck("B2", "direct-b2")
	app.arrange(groupA, a1, a2)
	app.arrange(groupB, b1, b2)

	// Without a click in the library, the group can only come from the server.
	page := openPage(t, 1100, 800)
	app.openDeck(page, a2)
	expectTitle(t, page, "A2")
	expectRailDecks(t, page, a1, a2)
}

func TestRailClickMovesTheDeckContent(t *testing.T) {
	app := start(t)
	group := app.createGroup("Group A")
	a1 := app.createDeck("A1", "n1-a1")
	a2 := app.createDeck("A2", "n1-a2")
	a3 := app.createDeck("A3", "n1-a3")
	app.arrange(group, a1, a2, a3)

	page := openPage(t, 1100, 800)
	app.openDeck(page, a1)
	expectTitle(t, page, "A1")

	railDeck(page, a2).Click()
	expectTitle(t, page, "A2")
	expectHash(t, page, a2)
	expectPreview(t, page, a2, "A2")
	railDeck(page, a2).ExpectClass("deck-item active")
	expectRailDecks(t, page, a1, a2, a3)
}

// The second click comes while the first deck still waits for its screens. Their
// late answer must not change what the second deck shows.
func TestRailRapidClicksSettleOnTheLastDeck(t *testing.T) {
	app := start(t)
	group := app.createGroup("Group A")
	a1 := app.createDeck("A1", "n2-a1")
	a2 := app.createDeck("A2", "n2-a2")
	a3 := app.createDeck("A3", "n2-a3")
	app.arrange(group, a1, a2, a3)

	page := openPage(t, 1100, 800)
	app.openDeck(page, a1)

	screens := holdFirst(t, page, "/api/v1/decks/"+a2+"/screens")
	railDeck(page, a2).Click()
	screens.expectHeld(t)
	railDeck(page, a3).Click()
	screens.finish(t)

	expectTitle(t, page, "A3")
	expectHash(t, page, a3)
	expectPreview(t, page, a3, "A3")
	expectActive(t, page, a3)
}

// The first request of the first navigation is answered only after the second
// navigation is complete.
func TestRailRapidClicksSettleOnTheLastDeckWithReversedNetwork(t *testing.T) {
	app := start(t)
	group := app.createGroup("Group A")
	a1 := app.createDeck("A1", "n4-a1")
	// Two versions and two screens would be easy to notice in the place of A3.
	a2 := app.uploadDeck("A2", "n4-a2", twoScreens(t, "A2", "A2 overview", "A2 details"))
	app.uploadVersion(a2, "n4-a2-v2", twoScreens(t, "A2 v2", "A2 overview v2", "A2 details v2"))
	a3 := app.createDeck("A3", "n4-a3")
	app.arrange(group, a1, a2, a3)

	page := openPage(t, 1100, 800)
	app.openDeck(page, a1)

	// The page has loaded, so the first request is the one of the first click.
	decks := holdFirst(t, page, "/api/v1/decks")
	railDeck(page, a2).Click()
	decks.expectHeld(t)
	railDeck(page, a3).Click()
	expectTitle(t, page, "A3")
	expectPreview(t, page, a3, "A3")

	decks.finishUnused(t)
	expectTitle(t, page, "A3")
	expectHash(t, page, a3)
	expectPreview(t, page, a3, "A3")
	page.Locator("#scope-switch").ExpectHidden()
	page.Locator("#version-list .version-card").ExpectCount(1)
	expectActive(t, page, a3)

	// It is still so a moment later.
	settle(t, page)
	expectTitle(t, page, "A3")
	expectHash(t, page, a3)
}

// The first navigation learns its group only after a deck of another group is
// open. A wrong group would show when the rail is drawn the next time, so the
// test then chooses another screen.
func TestRailCrossGroupNavigationSettlesOnTheCurrentGroupWithReversedNetwork(t *testing.T) {
	app := start(t)
	groupA, groupB := app.createGroup("Group A"), app.createGroup("Group B")
	a1 := app.createDeck("A1", "n5-a1")
	a2 := app.createDeck("A2", "n5-a2")
	app.arrange(groupA, a1, a2)
	b1 := app.uploadDeck("B1", "n5-b1", twoScreens(t, "B1", "B1 overview", "B1 details"))
	b2 := app.createDeck("B2", "n5-b2")
	app.arrange(groupB, b1, b2)

	page := openPage(t, 1100, 800)
	app.openDeck(page, a1)

	library := holdFirst(t, page, "/api/v1/library")
	railDeck(page, a2).Click()
	// Superseded any earlier, the first navigation would not ask for its group.
	library.expectHeld(t)
	// The decks of the other group are not in the rail.
	page.Evaluate("id => { location.hash = id; }", nil, b1)
	expectTitle(t, page, "B1")
	expectHash(t, page, b1)
	expectRailDecks(t, page, b1, b2)
	expectPreview(t, page, b1, "B1 overview")

	library.finishUnused(t)
	page.Locator(".screen-tree .screen-item").HasText("Details").Click()
	expectTitle(t, page, "B1")
	expectHash(t, page, b1)
	expectPreview(t, page, b1, "B1 details")
	expectRailDecks(t, page, b1, b2)
	expectActive(t, page, b1)

	// It is still so a moment later.
	settle(t, page)
	expectTitle(t, page, "B1")
	expectHash(t, page, b1)
	expectRailDecks(t, page, b1, b2)
}

func TestRailShowsOnlyTheDeckWhenTheLibraryFails(t *testing.T) {
	testRailWithLibrary(t, "r1", http.StatusInternalServerError, "{}")
}

func TestRailShowsOnlyTheDeckWhenTheLibraryLacksIt(t *testing.T) {
	testRailWithLibrary(t, "r2", http.StatusOK, `{"groups": [], "ungrouped": {"decks": []}}`)
}

// testRailWithLibrary opens a deck while the library gives the answer. The rail
// must not fall back to all decks.
func testRailWithLibrary(t *testing.T, key string, status int, body string) {
	app := start(t)
	group := app.createGroup("Group A")
	a1 := app.createDeck("A1", key+"-a1")
	a2 := app.createDeck("A2", key+"-a2")
	a3 := app.createDeck("A3", key+"-a3")
	app.arrange(group, a1, a2, a3)

	page := openPage(t, 1100, 800)
	page.Route("**/api/v1/library", func(route *testkit.Route) {
		route.Fulfill(status, "application/json", body)
	})
	app.openDeck(page, a2)
	expectTitle(t, page, "A2")
	expectRailOrder(t, page, a2)
}

func TestRailFollowsTheOrderOfTheLibrary(t *testing.T) {
	app := start(t)
	group := app.createGroup("Group A")
	a1 := app.createDeck("A1", "r3-a1")
	a2 := app.createDeck("A2", "r3-a2")
	a3 := app.createDeck("A3", "r3-a3")
	// The order in the library is not the order of registration.
	app.arrange(group, a3, a1, a2)
	if order := app.groupDecks(group); !slices.Equal(order, []string{a3, a1, a2}) {
		t.Fatalf("the library has the order %q", order)
	}

	page := openPage(t, 1100, 800)
	app.openDeck(page, a1)
	expectRailOrder(t, page, a3, a1, a2)
}
