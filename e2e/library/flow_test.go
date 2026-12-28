package library

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"mirageglass/internal/testkit"
)

// twoScreens builds an archive with the screens Overview and Details.
func twoScreens(t *testing.T, root, overview, details string) []byte {
	t.Helper()
	page := func(text string) string { return "<!doctype html><html><body>" + text + "</body></html>" }
	return testkit.MakeZip(t, map[string]string{
		"screens.json": toJSON(t, map[string]any{"screens": []map[string]string{
			{"key": "overview", "tag": "Overview", "entry": "overview/index.html"},
			{"key": "details", "tag": "Details", "entry": "details/index.html"},
		}}),
		"index.html":          page(root),
		"overview/index.html": page(overview),
		"details/index.html":  page(details),
	})
}

func TestFlowPersistsRollsBackAndPreservesViewer(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	source, target, empty := s.createGroup("Source"), s.createGroup("Target"), s.createGroup("Empty")
	first := s.createDeck("Visible A", "connected-a")
	hidden := s.createDeck("Hidden B", "connected-b")
	third := s.createDeck("Visible C", "connected-c")
	other := s.createDeck("Target D", "connected-d")
	multi := s.createDeckFrom("Multi Viewer", "connected-multi", twoScreens(t, "multi 1", "overview 1", "details 1"))
	s.upload("/api/v1/decks/"+multi.ID+"/versions", twoScreens(t, "multi 2", "overview 2", "details 2"),
		map[string]string{"idempotency_key": "connected-multi-v2"})
	for index, item := range []deck{first, hidden, third} {
		s.moveDeck(item.ID, source.ID, index)
	}
	s.moveDeck(other.ID, target.ID, 0)

	c := openConsole(t, s, testkit.ContextOptions{
		Width: 1280, Height: 900, Touch: true,
		Permissions: []string{"clipboard-read", "clipboard-write"},
	})
	c.expectServerState()

	// The search hides a sibling. Reordering must still use the full order of
	// the server and not the position among the visible cards.
	c.Locator("#lib-search").Fill("Visible")
	before := c.moves()
	c.card(third.ID).DragToAt(c.card(first.ID), 20, 3)
	reordered := []string{third.ID, first.ID, hidden.ID}
	waitEqual(t, "the order after a filtered drag", reordered, func() []string { return s.section(source.ID) })
	c.expectMoves(before + 1)
	c.expectSection(source.ID, reordered)

	// One drag reaches another project without a dialog.
	before = c.moves()
	c.card(hidden.ID).DragTo(c.project(target.ID))
	c.expectSection(target.ID, []string{other.ID, hidden.ID})
	c.expectMoves(before + 1)
	c.chooseScope(source.ID)
	c.card(first.ID).DragTo(c.project(empty.ID))
	c.expectSection(empty.ID, []string{first.ID})
	c.Reload()
	c.expectSection(empty.ID, []string{first.ID})

	// A project can be reordered too, but Ungrouped is never one of them.
	groupsBefore := s.groupIDs()
	before = c.moves()
	c.project(empty.ID).DragToAt(c.project(source.ID), 30, 2)
	waitEqual(t, "the project order changed", true, func() bool { return !slices.Equal(s.groupIDs(), groupsBefore) })
	c.expectMoves(before + 1)
	c.Locator("#project-nav #nav-ungrouped").ExpectCount(0)

	// The dialog moves a deck with the keyboard alone.
	c.chooseScope(source.ID)
	c.card(third.ID).Locator(".lib-kebab").Focus()
	c.Press("Enter")
	c.menuAction("rename").ExpectFocused()
	c.Press("ArrowDown")
	c.menuAction("move").ExpectFocused()
	c.Press("Enter")
	c.Locator("#dialog-cancel").ExpectFocused()
	c.confirmMove(target.ID, 2)
	inTarget := []string{other.ID, hidden.ID, third.ID}
	c.expectSection(target.ID, inTarget)

	// A failed request leaves no move behind, neither on the page nor on the
	// server.
	serverBefore := s.everything()
	c.Route("**/api/v1/decks/move", func(route *testkit.Route) {
		route.Fulfill(http.StatusInternalServerError, "application/json", `{"detail":"Injected move failure"}`)
	})
	c.openMoveDialog(third.ID)
	c.confirmMove(source.ID, 0)
	c.Locator("#dialog-overlay").ExpectVisible()
	c.Locator("#dialog-body").ExpectNotEmpty()
	equal(t, "the library after a failed move", s.everything(), serverBefore)
	c.Locator("#dialog-confirm").Click()
	c.Unroute("**/api/v1/decks/move")
	c.expectSection(target.ID, inTarget)

	// Another client deletes the destination. The page refreshes after the
	// rejection.
	c.openMoveDialog(other.ID)
	c.Locator("#dialog-move-group").SelectOption("group:" + source.ID)
	s.send(http.MethodDelete, "/api/v1/groups/"+source.ID, nil, http.StatusNoContent)
	c.Locator("#dialog-confirm").Click()
	c.Locator("#dialog-overlay").ExpectVisible()
	c.Locator("#dialog-confirm").Click()
	c.project(source.ID).ExpectCount(0)
	c.expectServerState()

	// Groups, names and favorites use the same records as an API client.
	c.Locator("#lib-new-group").Click()
	c.Locator("#dialog-input").Fill("Temporary")
	var temporary group
	c.expectPost("/api/v1/groups", http.StatusCreated, c.confirm).JSON(&temporary)
	c.project(temporary.ID).ExpectVisible()
	if !slices.Contains(s.groupIDs(), temporary.ID) {
		t.Fatal("the server does not have the new group")
	}
	c.project(temporary.ID).Locator(".lib-group-kebab").Click()
	c.menuAction("delete").Click()
	c.Locator("#dialog-cancel").ExpectFocused()
	c.Locator("#dialog-confirm").Click()
	c.project(temporary.ID).ExpectCount(0)
	c.Locator("#nav-all").Click()
	c.card(third.ID).Locator(".lib-kebab").Click()
	c.menuAction("rename").Click()
	c.Locator("#dialog-input").Fill("Visible C renamed")
	c.Locator("#dialog-confirm").Click()
	c.card(third.ID).Locator(".lib-card-name").ExpectText("Visible C renamed")
	c.card(multi.ID).Locator(".lib-pin").Click()
	waitEqual(t, "the favorite on the server", true, func() bool { return s.deck(multi.ID).Favorite })
	c.Locator("#nav-pinned").Click()
	c.card(multi.ID).ExpectVisible()

	// The viewer keeps its history, screens, comparison and stable links.
	c.Goto(s.url() + "/#" + multi.ID)
	c.Locator("#bar .title").ExpectText("Multi Viewer")
	c.Locator(".screen-tree .screen-item").ExpectCount(2)
	c.Locator("#version-list .version-card").ExpectCount(2)
	c.Locator(`#mode-switch button[data-mode="compare"]`).Click()
	c.Locator("#viewer").ExpectClass("compare")
	c.Capture("viewer-comparison")
	c.Locator(".screen-item").Nth(1).Click()
	c.Locator(`#scope-switch button[data-scope="screen"]`).Click()
	c.Locator("#version-list .version-card").ExpectCount(2)
	c.Locator("#copy").Click()
	waitEqual(t, "the clipboard", s.url()+"/v/"+multi.ID+"/details/", func() string {
		var text string
		c.Evaluate("navigator.clipboard.readText()", &text)
		return text
	})
	s.send(http.MethodGet, "/v/"+multi.ID+"/", nil, http.StatusOK)
	s.send(http.MethodGet, "/v/"+multi.ID+"/v1/", nil, http.StatusOK)
	waitEqual(t, "the visit is on the server", true, func() bool { return s.deck(multi.ID).LastViewedAt != nil })
	c.Locator("#to-library").Click()
	c.Locator("#nav-recent").Click()
	c.card(multi.ID).ExpectVisible()
	final := c.expectServerState()
	c.Reload()
	equal(t, "the library after a reload", c.expectServerState(), final)
	c.expectNoTrouble()
}

func TestFlowSelectAllMovesHiddenDecksInOneRequest(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	source, target := s.createGroup("Large source"), s.createGroup("Destination")
	ids := []string{}
	for index := range 30 {
		ids = append(ids, s.createDeck(fmt.Sprintf("Batch %02d", index), fmt.Sprintf("batch-%d", index)).ID)
	}
	s.moveDecks(ids, source.ID)

	c := openConsole(t, s, size(1440, 1000))
	c.chooseScope(source.ID)
	c.cards().ExpectCount(24)
	c.Locator("#load-more").ExpectVisible()
	c.Capture("large-library-desktop")
	c.enableSelection()
	c.Locator("#select-all").Click()
	c.card(ids[0]).DragTo(c.project(target.ID))
	waitEqual(t, "the destination of the whole selection", ids, func() []string { return s.section(target.ID) })
	c.expectBatch(ids)
	equal(t, "the source", s.section(source.ID), []string{})
	c.Reload()
	c.expectSection(target.ID, ids)

	// A small screen moves the selection without dragging, and the page is not
	// wider than the screen.
	c.SetViewport(390, 844)
	c.WaitForFunction("() => innerWidth === 390")
	var fits bool
	c.Evaluate("document.documentElement.scrollWidth <= window.innerWidth", &fits)
	equal(t, "the page fits a small screen", fits, true)
	c.Locator("#lib-scroll").Evaluate("element => { element.scrollTop = 0; }", nil)
	c.Capture("large-library-mobile")
	c.enableSelection()
	c.Locator("#select-all").Click()
	c.Locator("#move-target").SelectOption("ungrouped")
	c.Locator("#bulk-move").Click()
	waitEqual(t, "the ungrouped decks", ids, func() []string { return s.section(ungrouped) })
	c.SetViewport(1440, 1000)
	c.WaitForFunction("() => innerWidth === 1440")
	c.expectSection(ungrouped, ids)
	for _, item := range s.library().Ungrouped.Decks {
		if item.GroupID != nil {
			t.Fatalf("%s still belongs to %s", item.Name, *item.GroupID)
		}
	}
}

func TestFlowRangeSelectionDragsAsOneBatch(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	source, target := s.createGroup("Range source"), s.createGroup("Range destination")
	ids := []string{}
	for index := range 6 {
		ids = append(ids, s.createDeck(fmt.Sprintf("Range %d", index), fmt.Sprintf("range-%d", index)).ID)
	}
	s.moveDecks(ids, source.ID)

	c := openConsole(t, s, size(1440, 1000))
	c.chooseScope(source.ID)
	c.card(ids[1]).Click(testkit.Control)
	c.card(ids[4]).Click(testkit.Shift)
	c.Locator("#library").ExpectVisible()
	c.card(ids[2]).DragTo(c.project(target.ID))
	waitEqual(t, "the destination of the range", ids[1:5], func() []string { return s.section(target.ID) })
	c.expectBatch(ids[1:5])
	equal(t, "the source", s.section(source.ID), []string{ids[0], ids[5]})
}

func TestFlowLegacyFavoritesMergeOnce(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	old, shared := s.createDeck("Browser favorite", "favorite-old"), s.createDeck("API favorite", "favorite-shared")
	s.setFavorite(shared.ID, true)

	// The favorites of earlier versions are only in the browser.
	browser := launchBrowser(t)
	c := &console{browser.NewContext(testkit.ContextOptions{}).NewPage(), t, s}
	c.AddInitScript("localStorage.setItem('mg.library.pinned', " + toJSON(t, toJSON(t, []string{old.ID})) + ");")
	c.Goto(s.url() + "/")
	waitEqual(t, "the old favorite is on the server", true, func() bool { return s.deck(old.ID).Favorite })
	c.Locator("#nav-pinned").Click()
	c.card(old.ID).ExpectVisible()
	c.card(shared.ID).ExpectVisible()

	// From then on the server decides, although the browser keeps its list.
	s.setFavorite(old.ID, false)
	c.Reload()
	c.Locator("#nav-pinned").Click()
	c.card(old.ID).ExpectCount(0)
	c.card(shared.ID).ExpectVisible()
	equal(t, "the old favorite", s.deck(old.ID).Favorite, false)

	fresh := &console{browser.NewContext(testkit.ContextOptions{}).NewPage(), t, s}
	fresh.Goto(s.url() + "/")
	fresh.Locator("#nav-pinned").Click()
	fresh.card(shared.ID).ExpectVisible()
	fresh.card(old.ID).ExpectCount(0)
}

func TestFlowVersionNotesAreShared(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	created := s.createDeck("Version notes", "notes-ui-v1")
	versionPath := "/api/v1/decks/" + created.ID + "/versions"
	s.upload(versionPath, testkit.MakeZip(t, map[string]string{
		"index.html": "<html><body>Second version</body></html>",
	}), map[string]string{"idempotency_key": "notes-ui-v2", "note": "Initial API note"})

	c := newConsole(t, s, size(1440, 1000))
	c.Goto(s.url() + "/#" + created.ID)
	c.Locator(`#version-list .version-card[data-version="2"] .version-note`).ExpectText("Initial API note")
	if len(c.posts("/decks/"+created.ID+"/visit")) == 0 {
		t.Fatal("the page did not record the visit")
	}
	if s.deck(created.ID).LastViewedAt == nil {
		t.Fatal("the server did not record the visit")
	}

	// Editing the note of an old version changes neither the active version nor
	// the preview.
	const note = "Saved from the console\nReview <spacing> & contrast"
	older, frame := c.Locator(`#version-list .version-card[data-version="1"]`), c.Locator("#frame-a")
	older.Click()
	older.ExpectClass("version-card selectable viewing")
	preview := "/v/" + created.ID + "/v1/"
	frame.ExpectAttribute("src", preview)
	older.Locator(`.edit-note[data-action="edit-note"]`).Click()
	c.Locator("#dialog-note").Fill(note)
	c.Locator("#dialog-confirm").Click()
	older.Locator(".version-note").ExpectText(note)
	older.ExpectClass("version-card selectable viewing")
	source, _ := frame.Attribute("src")
	equal(t, "the preview", source, preview)
	versions := s.versions(created.ID)
	equal(t, "the active version", versions.ActiveVersion, 2)
	index := slices.IndexFunc(versions.Items, func(item version) bool { return item.Version == 1 })
	if index < 0 {
		t.Fatal("version 1 is gone")
	}
	equal(t, "the note on the server", versions.Items[index].Note, note)

	// A refresh and a full reload show what another client wrote.
	s.send(http.MethodPatch, versionPath+"/1", map[string]any{"note": "Updated by an API agent"}, http.StatusOK)
	c.Locator("#library-refresh").Click()
	older.Locator(".version-note").ExpectText("Updated by an API agent")
	c.Reload()
	older.Locator(".version-note").ExpectText("Updated by an API agent")
	equal(t, "the active version at the end", s.versions(created.ID).ActiveVersion, 2)
}

// clickTwice confirms a dialog with two clicks in a row, which must still count
// as one.
const clickTwice = "button => { button.click(); button.click(); }"

// uploads returns how many decks and versions the page has uploaded.
func (c *console) uploads() int {
	count := 0
	for _, request := range c.Requests() {
		if request.Method == http.MethodPost &&
			(strings.HasSuffix(request.URL, "/api/v1/decks") || strings.Contains(request.URL, "/versions")) {
			count++
		}
	}
	return count
}

// uploadVersion drops an archive on the dialog of the viewer and waits until the
// new version is active.
func (c *console) uploadVersion(deckID string, archive []byte, active int) {
	c.t.Helper()
	before := c.uploads()
	c.Locator("#viewer-more").Click()
	c.menuAction("upload-version").Click()
	c.Locator("#dialog-title").ExpectText(c.label("uploadVersion"))
	confirm := c.Locator("#dialog-confirm")
	confirm.ExpectDisabled()
	c.Locator(".upload-dropzone").Evaluate(`(dropzone, encoded) => {
		const bytes = Uint8Array.from(atob(encoded), char => char.charCodeAt(0));
		const transfer = new DataTransfer();
		transfer.items.add(new File([bytes], 'deck.zip', {type: 'application/zip'}));
		for (const type of ['dragover', 'drop']) {
			dropzone.dispatchEvent(new DragEvent(type, {bubbles: true, cancelable: true, dataTransfer: transfer}));
		}
	}`, nil, base64.StdEncoding.EncodeToString(archive))
	c.Locator(".upload-file-name").ExpectText("deck.zip")
	confirm.ExpectEnabled()
	confirm.Evaluate(clickTwice, nil)
	waitEqual(c.t, "the active version", active, func() int { return c.server.versions(deckID).ActiveVersion })
	c.Locator("#dialog-overlay").ExpectHidden()
	c.Locator("#viewer-more").Within(waitLimit).ExpectEnabled()
	c.settle()
	waitEqual(c.t, "uploads", before+1, c.uploads)
}

func TestFlowUploadAndDownloadRoundTrip(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	older := s.createDeck("Older deck", "ui-upload-older")
	c := openConsole(t, s, size(1280, 900))
	confirm := c.Locator("#dialog-confirm")

	// Both fields are required, and confirming twice uploads once.
	c.Locator("#library-more").Click()
	c.menuAction("upload").Click()
	c.Locator("#dialog-title").ExpectText(c.label("uploadDeck"))
	c.Locator(".upload-dropzone").ExpectVisible()
	c.Locator(".upload-dropzone").ExpectTextContains(c.label("dropZip"))
	confirm.ExpectDisabled()
	c.Locator(`[data-dialog-field="name"]`).Fill("Uploaded deck")
	confirm.ExpectDisabled()
	c.Locator(`[data-dialog-field="file"]`).SetInputFiles(testkit.InputFile{
		Name: "deck.zip", MIMEType: "application/zip", Data: twoScreens(t, "Deck root", "overview one", "details one"),
	})
	confirm.ExpectEnabled()
	before := c.uploads()
	confirm.Evaluate(clickTwice, nil)
	c.Locator("#dialog-overlay").ExpectHidden()
	waitEqual(t, "the first ungrouped deck", "Uploaded deck", func() string { return s.library().Ungrouped.Decks[0].Name })
	decks := s.library().Ungrouped.Decks
	equal(t, "the second ungrouped deck", decks[1].ID, older.ID)
	uploaded := decks[0]
	c.settle()
	waitEqual(t, "uploads", before+1, c.uploads)
	c.card(uploaded.ID).ExpectVisible()

	c.card(uploaded.ID).Click()
	c.Locator("#app").ExpectVisible()
	c.Locator("#viewer-more").ExpectVisible()
	c.Locator("#download-version").ExpectEnabled()
	label, _ := c.Locator("#download-version").Attribute("aria-label")
	equal(t, "the label of the download button", label, c.label("download"))

	c.uploadVersion(uploaded.ID, twoScreens(t, "Deck root", "overview one", "details two"), 2)
	c.uploadVersion(uploaded.ID, twoScreens(t, "Deck root", "overview three", "details two"), 3)

	// Overview changed only in the versions 1 and 3 of the deck. The history of
	// the screen calls them v1 and v2, but the download is still version 3.
	c.Locator(`#scope-switch button[data-scope="screen"]`).Click()
	c.Locator("#history-count").ExpectTextContains("2")
	c.Locator(".version-card.viewing .version-number").ExpectText("v2")
	downloaded := c.ExpectDownload(func() { c.Locator("#download-version").Click() })
	equal(t, "the name of the download", downloaded.SuggestedFilename, uploaded.ID+"_v3.zip")
	if text := readEntry(t, downloaded.Data, "overview/index.html"); !strings.Contains(text, "overview three") {
		t.Fatalf("the downloaded overview is %q", text)
	}

	// The downloaded archive can be uploaded as the next version.
	c.uploadVersion(uploaded.ID, downloaded.Data, 4)
	ready := []int{}
	for _, item := range s.versions(uploaded.ID).Items {
		if item.Status == "ready" {
			ready = append(ready, item.Version)
		}
	}
	equal(t, "the ready versions", ready, []int{1, 2, 3, 4})

	// A broken archive ends in a dialog of the console and leaves the active
	// version alone.
	before = c.uploads()
	c.Locator("#viewer-more").Click()
	c.menuAction("upload-version").Click()
	c.Locator(`[data-dialog-field="file"]`).SetInputFiles(testkit.InputFile{
		Name: "broken.zip", MIMEType: "application/zip", Data: []byte("not a zip"),
	})
	confirm.Evaluate(clickTwice, nil)
	c.Locator("#dialog-title").Within(waitLimit).ExpectText(c.label("actionFailed"))
	c.Locator("#dialog-body").ExpectNotEmpty()
	waitEqual(t, "uploads", before+1, c.uploads)
	equal(t, "the active version", s.versions(uploaded.ID).ActiveVersion, 4)
	confirm.Click()
}

func readEntry(t *testing.T, archive []byte, name string) string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	file, err := reader.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// createSubgroup creates a group below another one with the menu of the sidebar.
func (c *console) createSubgroup(parentID, name string) group {
	c.t.Helper()
	c.project(parentID).Locator(".lib-group-kebab").Click()
	c.menuAction("new-subgroup").Click()
	c.Locator("#dialog-group-parent").ExpectValue("group:" + parentID)
	c.Locator("#dialog-input").Fill(name)
	var created group
	c.expectPost("/api/v1/groups", http.StatusCreated, c.confirm).JSON(&created)
	expectParent(c.t, created, parentID)
	c.project(created.ID).ExpectVisible()
	return created
}

func (c *console) confirm() {
	c.t.Helper()
	c.Locator("#dialog-confirm").Click()
}

func expectParent(t *testing.T, item group, want string) {
	t.Helper()
	if item.ParentID == nil || *item.ParentID != want {
		t.Fatalf("the group %s is %s, want the parent %s", item.Name, toJSON(t, item), want)
	}
}

func TestFlowThreeLevelGroups(t *testing.T) {
	t.Parallel()
	s := startServer(t, nil)
	project, archive, other := s.createGroup("FlowGate"), s.createGroup("Archive"), s.createGroup("Other project")
	otherVersion := s.createSubgroup("v0.2", other.ID)
	direct := s.createDeck("Project overview", "hierarchy-browser-direct")
	leaf := s.createDeck("Screen layout", "hierarchy-browser-leaf")
	loose := s.createDeck("Unclassified design", "hierarchy-browser-loose")
	s.moveDeck(direct.ID, project.ID, 0)

	c := openConsole(t, s, size(1280, 900))
	version := c.createSubgroup(project.ID, "v0.2")
	layout := c.createSubgroup(version.ID, "Layout")
	c.project(layout.ID).ExpectAttribute("data-depth", "2")
	s.moveDeck(leaf.ID, layout.ID, 0)
	c.Reload()

	// Only direct members are shown at first, even when subgroups have decks.
	subgroups := c.Locator("#include-subgroups")
	c.chooseScope(project.ID)
	subgroups.ExpectChecked(false)
	c.cards().ExpectCount(1)
	c.card(direct.ID).ExpectVisible()
	subgroups.Check()
	c.cards().ExpectCount(2)
	c.card(leaf.ID).Locator(".thumb-overlay").ExpectText("FlowGate / v0.2 / Layout")
	c.Locator(`#lib-sort option[value="manual"]`).ExpectDisabled()
	c.Capture("hierarchy-include-subgroups")
	subgroups.Uncheck()
	c.cards().ExpectCount(1)

	// A collapsed project stays collapsed after a reload.
	toggle := c.project(project.ID).Locator(".group-toggle")
	c.Locator("#nav-all").Click()
	toggle.Click()
	toggle.ExpectAttribute("aria-expanded", "false")
	c.project(version.ID).ExpectCount(0)
	c.Reload()
	c.project(version.ID).ExpectCount(0)
	toggle.Click()
	c.project(layout.ID).ExpectVisible()
	c.chooseScope(layout.ID)
	c.Locator("#current-crumb").ExpectText("FlowGate / v0.2 / Layout")
	c.project(layout.ID).Locator(".side-link").ExpectAttribute("aria-current", "page")
	c.Capture("hierarchy-three-level")

	// A group cannot be moved into itself or anything below it.
	c.project(version.ID).Locator(".lib-group-kebab").Click()
	c.menuAction("move").Click()
	parent := c.Locator("#dialog-group-parent")
	parent.ExpectVisible()
	var options []string
	parent.Locator("option").EvaluateAll("options => options.map(option => option.value)", &options)
	for _, excluded := range []group{version, layout} {
		if slices.Contains(options, "group:"+excluded.ID) {
			t.Fatalf("%s is offered as a destination", excluded.Name)
		}
	}
	parent.SelectOption("group:" + archive.ID)
	c.expectPost("/groups/"+version.ID+"/move", http.StatusOK, c.confirm)
	c.Locator("#current-crumb").ExpectText("Archive / v0.2 / Layout")
	library, everything := s.library(), s.everything()
	equal(t, "the decks of the moved subgroup", library.section(t, layout.ID), []string{leaf.ID})
	equal(t, "the decks of the old parent", library.section(t, project.ID), []string{direct.ID})
	expectParent(t, library.group(t, version.ID), archive.ID)

	// Deleting a group that is not empty is explained and changes nothing.
	c.settle()
	c.project(archive.ID).Locator(".lib-group-kebab").Click()
	c.menuAction("delete").Click()
	c.Locator("#dialog-overlay").ExpectVisible()
	c.Locator("#dialog-cancel").ExpectHidden()
	c.confirm()
	equal(t, "the library after the refused deletion", s.everything(), everything)

	// Destinations with the same name are told apart by their full paths.
	c.Locator("#nav-ungrouped").Click()
	c.cards().ExpectCount(1)
	c.card(loose.ID).ExpectVisible()
	c.openMoveDialog(loose.ID)
	destination := c.Locator("#dialog-move-group")
	destination.Locator(`option[value="group:` + version.ID + `"]`).ExpectText("Archive / v0.2")
	destination.Locator(`option[value="group:` + otherVersion.ID + `"]`).ExpectText("Other project / v0.2")
	destination.SelectOption("group:" + layout.ID)
	c.expectPost("/api/v1/decks/move", http.StatusOK, c.confirm)
	equal(t, "the decks of the subgroup", sorted(s.section(layout.ID)...), sorted(leaf.ID, loose.ID))
	equal(t, "the ungrouped decks", s.section(ungrouped), []string{})

	// The address of a deck shows the current path of its group.
	c.settle()
	c.Goto(s.url() + "/#" + leaf.ID)
	c.Locator("#app").ExpectVisible()
	c.Locator("#viewer-group").ExpectText("Archive / v0.2 / Layout")
	c.Frame("#frame-a").Locator("body").ExpectText("Screen layout")
	c.project(layout.ID).Locator(".side-link").ExpectAttribute("aria-current", "page")
	c.Capture("hierarchy-viewer-path")
	s.send(http.MethodGet, "/v/"+leaf.ID+"/v1/", nil, http.StatusOK)

	// Selecting everything below a project moves the decks of its subgroups
	// together, and no deck of another project.
	c.chooseScope(archive.ID)
	c.cards().ExpectCount(0)
	c.settle()
	subgroups.Check()
	c.cards().ExpectCount(2)
	c.enableSelection()
	c.Locator("#select-all").Click()
	c.Locator("#lib-groups .lib-card.selected").ExpectCount(2)
	c.Locator(`#move-target option[value="group:` + otherVersion.ID + `"]`).ExpectText("Other project / v0.2")
	c.Locator("#move-target").SelectOption("group:" + otherVersion.ID)
	c.Capture("hierarchy-subgroups-selection")
	moved := c.expectPost("/api/v1/decks/move", http.StatusOK, func() { c.Locator("#bulk-move").Click() })
	equal(t, "the decks in the request", sorted(movedDecks(t, moved.Request)...), sorted(leaf.ID, loose.ID))
	c.cards().ExpectCount(0)
	library = s.library()
	equal(t, "the decks of the destination", sorted(library.section(t, otherVersion.ID)...), sorted(leaf.ID, loose.ID))
	for _, item := range []group{archive, version, layout} {
		equal(t, "the decks of "+item.Name, library.section(t, item.ID), []string{})
	}
	equal(t, "the decks of the first project", library.section(t, project.ID), []string{direct.ID})
	everyDeck := library.section(t, ungrouped)
	for _, item := range library.Groups {
		everyDeck = append(everyDeck, deckIDs(item.Decks)...)
	}
	equal(t, "all decks, each in one place", sorted(everyDeck...), sorted(direct.ID, leaf.ID, loose.ID))
	c.settle()
	c.Goto(s.url() + "/#" + leaf.ID)
	c.Locator("#viewer-group").ExpectText("Other project / v0.2")
	c.Frame("#frame-a").Locator("body").ExpectText("Screen layout")

	// While a dialog for reordering is open, another client moves the group. The
	// page must not send back the parent that it remembers.
	s.createSubgroup("Reorder sibling", archive.ID)
	c.Goto(s.url() + "/")
	c.project(version.ID).Locator(".lib-group-kebab").Click()
	c.menuAction("reorder").Click()
	c.Locator("#dialog-group-index").ExpectValue("1")
	c.Locator("#dialog-group-index").SelectOption("0")
	s.send(http.MethodPost, "/api/v1/groups/"+version.ID+"/move",
		map[string]any{"parent_id": project.ID, "index": 0}, http.StatusOK)
	response := c.expectPost("/groups/"+version.ID+"/move", http.StatusOK, c.confirm)
	var sent map[string]any
	response.Request.JSON(t, &sent)
	equal(t, "the request to reorder", sent, map[string]any{"index": 0.0})
	var answer group
	response.JSON(&answer)
	expectParent(t, answer, project.ID)
	library = s.library()
	expectParent(t, library.group(t, version.ID), project.ID)
	expectParent(t, library.group(t, layout.ID), version.ID)
	c.project(version.ID).Locator(".side-link").ExpectAttribute("title", "FlowGate / v0.2")
	if errors := c.Errors(); len(errors) > 0 {
		t.Fatalf("script errors %q", errors)
	}
}

func TestFlowSidebarHasNoHorizontalOverflow(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile(filepath.Join(testkit.ProjectRoot(t), "web", "app.css"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{
		"TimeWeaver", "FlowGate", "MirageGlass", "ToolHub", "FlowGate v0.2",
		strings.Repeat("An extremely long project name with multiple screen versions ", 5),
	}
	var rows strings.Builder
	for index := range 30 {
		name := names[index%len(names)]
		fmt.Fprintf(&rows, `<div class="project-item"><button class="side-link" aria-label="%s">`+
			`<span class="project-dot"></span><span class="project-name">%s</span><span class="count">%d</span></button>`+
			`<button class="lib-group-kebab" aria-label="Group actions">⋮</button></div>`, name, name, index+100)
	}
	page := launchBrowser(t).NewPage(1440, 600)
	page.SetContent(`<!doctype html><html><head><meta charset="utf-8"><style>` + string(css) +
		`</style></head><body><div class="shell"><aside class="sidebar">` +
		`<div class="side-heading"><span class="side-label">Projects</span></div>` +
		`<div id="project-nav">` + rows.String() + `</div>` +
		`<div class="sidebar-subsection"><button class="side-link">Ungrouped</button></div>` +
		`<div class="sidebar-spacer"></div></aside><main class="main"></main></div></body></html>`)
	for _, width := range []int64{1440, 768, 390} {
		page.SetViewport(width, 600)
		page.WaitForFunction("width => innerWidth === width", width)
		var got struct {
			ScrollWidth, ClientWidth, ScrollHeight, ClientHeight int
			OverflowX                                            string
			MisplacedButtons, ClippedMenus                       int
			TruncatedLongName                                    bool
		}
		page.Evaluate(`() => {
			const nav = document.querySelector('#project-nav');
			const rows = Array.from(nav.querySelectorAll('.project-item'));
			const buttons = rows.map(row => row.querySelector('.lib-group-kebab'));
			const right = element => element.getBoundingClientRect().right;
			return {
				ScrollWidth: nav.scrollWidth,
				ClientWidth: nav.clientWidth,
				ScrollHeight: nav.scrollHeight,
				ClientHeight: nav.clientHeight,
				OverflowX: getComputedStyle(nav).overflowX,
				MisplacedButtons: rows.filter((row, index) => right(buttons[index]) > right(row) + 1).length,
				ClippedMenus: buttons.filter(button => right(button) > right(nav) + 1).length,
				TruncatedLongName: [...nav.querySelectorAll('.project-name')].some(name =>
					name.scrollWidth > name.clientWidth && getComputedStyle(name).textOverflow === 'ellipsis'),
			};
		}`, &got)
		if got.OverflowX != "hidden" || got.ScrollWidth > got.ClientWidth+1 || got.ScrollHeight <= got.ClientHeight ||
			got.MisplacedButtons != 0 || got.ClippedMenus != 0 || !got.TruncatedLongName {
			t.Fatalf("at the width %d the sidebar is %+v", width, got)
		}
	}
}
