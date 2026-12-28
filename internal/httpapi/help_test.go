package httpapi_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"mirageglass/internal/config"
	"mirageglass/internal/testkit"
)

type helpDocument struct {
	Service  string
	Version  string
	Summary  string
	Workflow []string
	Gotchas  []string
	Auth     struct {
		Scheme      string
		RequiredFor []string `json:"required_for"`
	}
	Endpoints []helpEndpoint
	Examples  map[string]string
}

type helpEndpoint struct {
	Method      string
	Path        string
	Auth        *bool
	Description string
	FormFields  map[string]any `json:"form_fields"`
	StatusCodes map[string]any `json:"status_codes"`
}

func (e helpEndpoint) operation() string { return e.Method + " " + e.Path }

type openAPIDocument struct {
	Info  struct{ Title, Version string }
	Paths map[string]map[string]json.RawMessage
}

// operations returns "METHOD /path" for everything in the specification whose
// path has the prefix and whose method is one of the given ones.
func (d openAPIDocument) operations(prefix string, methods ...string) []string {
	list := []string{}
	for path, operations := range d.Paths {
		for method := range operations {
			if strings.HasPrefix(path, prefix) && slices.Contains(methods, method) {
				list = append(list, strings.ToUpper(method)+" "+path)
			}
		}
	}
	slices.Sort(list)
	return list
}

func readHelp(t *testing.T) (helpDocument, openAPIDocument, *testkit.Instance) {
	t.Helper()
	app := testkit.Start(t, testkit.Options{})
	var help helpDocument
	response := app.Get(t, "/api/v1/help")
	expectStatus(t, response, 200)
	response.JSON(t, &help)
	var specification openAPIDocument
	response = app.Get(t, "/openapi.json")
	expectStatus(t, response, 200)
	response.JSON(t, &specification)
	return help, specification, app
}

func TestHelpRequiresNoAuth(t *testing.T) {
	app := testkit.Start(t, testkit.Options{})
	response := app.Get(t, "/api/v1/help")
	expectStatus(t, response, 200)
	if got := response.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("content type %q", got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q", got)
	}
	var help helpDocument
	if response.JSON(t, &help); help.Service != "MirageGlass" {
		t.Errorf("service %q", help.Service)
	}
	expectStatus(t, app.Do(t, http.MethodHead, "/api/v1/help", nil, nil), 405)
}

func TestHelpTopLevelShape(t *testing.T) {
	help, _, app := readHelp(t)
	var keys map[string]any
	app.Get(t, "/api/v1/help").JSON(t, &keys)
	for _, key := range []string{
		"service", "version", "summary", "auth", "workflow", "endpoints", "examples", "gotchas",
	} {
		if _, ok := keys[key]; !ok {
			t.Errorf("no %s", key)
		}
	}
	if len(help.Workflow) == 0 || len(help.Gotchas) == 0 || len(help.Endpoints) == 0 {
		t.Fatal("an empty section")
	}
	for _, text := range slices.Concat(help.Workflow, help.Gotchas) {
		if strings.TrimSpace(text) == "" {
			t.Error("an empty entry")
		}
	}
	seen := map[string]bool{}
	for _, endpoint := range help.Endpoints {
		if seen[endpoint.operation()] {
			t.Errorf("%s is documented twice", endpoint.operation())
		}
		seen[endpoint.operation()] = true
	}
}

func TestHelpAuthBlockListsTheProtectedEndpoints(t *testing.T) {
	help, specification, _ := readHelp(t)
	if help.Auth.Scheme != "Bearer" {
		t.Errorf("scheme %q", help.Auth.Scheme)
	}
	required := slices.Sorted(slices.Values(help.Auth.RequiredFor))
	if want := specification.operations("/api/v1/", "post", "put", "patch", "delete"); !slices.Equal(required, want) {
		t.Errorf("required_for %q, want %q", required, want)
	}
}

func TestEveryHelpEndpointIsComplete(t *testing.T) {
	help, _, _ := readHelp(t)
	for _, endpoint := range help.Endpoints {
		if endpoint.Method == "" || endpoint.Path == "" || endpoint.Auth == nil ||
			strings.TrimSpace(endpoint.Description) == "" {
			t.Errorf("incomplete: %+v", endpoint)
		}
	}
}

func TestHelpDocumentsFormFieldsAndStatusCodesOfCreateDeck(t *testing.T) {
	help, _, _ := readHelp(t)
	index := slices.IndexFunc(help.Endpoints, func(endpoint helpEndpoint) bool {
		return endpoint.operation() == "POST /api/v1/decks"
	})
	if index < 0 {
		t.Fatal("not documented")
	}
	for _, field := range []string{"file", "name", "idempotency_key", "note"} {
		if _, ok := help.Endpoints[index].FormFields[field]; !ok {
			t.Errorf("no form field %s", field)
		}
	}
	for _, status := range []string{"200", "201", "400", "401", "500"} {
		if _, ok := help.Endpoints[index].StatusCodes[status]; !ok {
			t.Errorf("no status code %s", status)
		}
	}
}

func TestHelpAuthFlagsMatchTheAuthBlock(t *testing.T) {
	help, _, _ := readHelp(t)
	for _, endpoint := range help.Endpoints {
		required := slices.Contains(help.Auth.RequiredFor, endpoint.operation())
		if endpoint.Auth == nil || *endpoint.Auth != required {
			t.Errorf("%s: the flag differs from required_for", endpoint.operation())
		}
	}
}

func TestHelpAndSpecificationListTheSameEndpoints(t *testing.T) {
	help, specification, _ := readHelp(t)
	methods := []string{"get", "post", "put", "patch", "delete"}
	normalize := func(operation string) string { return strings.TrimRight(operation, "/") }
	known, documented := map[string]bool{}, map[string]bool{}
	for _, operation := range specification.operations("/", methods...) {
		known[normalize(operation)] = true
	}
	for _, endpoint := range help.Endpoints {
		documented[endpoint.operation()] = true
		if !known[normalize(endpoint.operation())] {
			t.Errorf("help lists %s, which does not exist", endpoint.operation())
		}
	}
	for _, operation := range specification.operations("/api/v1/", methods...) {
		if !documented[operation] {
			t.Errorf("help does not list %s", operation)
		}
	}
}

func TestHelpPythonExampleIsNotCurlBased(t *testing.T) {
	help, _, _ := readHelp(t)
	for _, part := range []string{"requests.post", "idempotency_key", "Authorization"} {
		if !strings.Contains(help.Examples["create_deck_python"], part) {
			t.Errorf("no %s in the example", part)
		}
	}
}

func TestHelpIsInTheSpecification(t *testing.T) {
	_, specification, _ := readHelp(t)
	if _, ok := specification.Paths["/api/v1/help"]; !ok {
		t.Error("not found")
	}
}

func TestHelpAndSpecificationShowTheProgramVersion(t *testing.T) {
	help, specification, _ := readHelp(t)
	if help.Version != config.Version || specification.Info.Version != config.Version {
		t.Errorf("help %q, specification %q, program %q", help.Version, specification.Info.Version, config.Version)
	}
}

func TestSpecificationPages(t *testing.T) {
	app := testkit.Start(t, testkit.Options{})
	for path, want := range map[string]struct{ contentType, text string }{
		"/openapi.json":         {"application/json", `{"openapi":"3.1.0","info":{"title":"MirageGlass",`},
		"/docs":                 {"text/html; charset=utf-8", "url: '/openapi.json'"},
		"/docs/oauth2-redirect": {"text/html; charset=utf-8", "oauth2"},
		"/redoc":                {"text/html; charset=utf-8", `spec-url="/openapi.json"`},
	} {
		response := app.Get(t, path)
		expectStatus(t, response, 200)
		if got := response.Header.Get("Content-Type"); got != want.contentType {
			t.Errorf("%s: content type %q", path, got)
		}
		if !strings.Contains(string(response.Body), want.text) {
			t.Errorf("%s: no %q", path, want.text)
		}
		if _, ok := response.Header["Cache-Control"]; ok {
			t.Errorf("%s: unexpected Cache-Control", path)
		}
		head := app.Do(t, http.MethodHead, path, nil, nil)
		expectStatus(t, head, 200)
		if len(head.Body) != 0 {
			t.Errorf("%s: HEAD returned a body", path)
		}
		expectStatus(t, app.Do(t, http.MethodPost, path, nil, nil), 405)
	}
}
