package httpapi

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// check parses a JSON body, reads it and returns "type at location" per issue.
func check(t *testing.T, contentType, text string, read func(body *JSONBody)) []string {
	t.Helper()
	body, err := parseJSONBody(contentType, []byte(text))
	if err == nil {
		read(body)
		err = body.Err()
	}
	if err == nil {
		return nil
	}
	var invalid *validationError
	if !errors.As(err, &invalid) {
		return []string{err.Error()}
	}
	var problems []string
	for _, issue := range invalid.issues {
		location, _ := json.Marshal(issue.Location)
		problems = append(problems, issue.Type+" at "+string(location))
	}
	return problems
}

func TestJSONBodyProblems(t *testing.T) {
	name := func(b *JSONBody) { b.String("name", 3) }
	parent := func(b *JSONBody) { b.OptionalString("parent_id", 1) }
	index := func(b *JSONBody) { b.Int("index", 0) }
	favorite := func(b *JSONBody) { b.Bool("favorite") }
	ids := func(b *JSONBody) { b.StringList("deck_ids", 1, 2) }
	for _, item := range []struct {
		text string
		read func(*JSONBody)
		want string
	}{
		{`{"name":"\ud55c\uae00\uc790"}`, name, ""},
		{`{"name":"four"}`, name, `string_too_long at ["body","name"]`},
		{`{"name":1}`, name, `string_type at ["body","name"]`},
		{`{"name":"\ud83d\ude00"}`, name, ""},
		{`{"name":"\ud83d"}`, name, `string_unicode at ["body","name"]`},
		{`{"name":"\\ud83d"}`, func(b *JSONBody) { b.String("name", 0) }, ""},
		{`{}`, name, `missing at ["body","name"]`},
		{`[]`, name, `model_attributes_type at ["body"]`},
		{`null`, name, `missing at ["body"]`},
		{``, name, `missing at ["body"]`},
		{`{"name":}`, name, `json_invalid at ["body",8]`},
		{"{\"name\":\"\xff\"}", name, "400: There was an error parsing the body"},
		{`{"parent_id":null}`, parent, ""},
		{`{"parent_id":""}`, parent, `string_too_short at ["body","parent_id"]`},
		{`{"parent_id":[]}`, parent, `string_type at ["body","parent_id"]`},
		{`{"index":0}`, index, ""},
		{`{"index":-1}`, index, `greater_than_equal at ["body","index"]`},
		{`{"index":1.0}`, index, `int_type at ["body","index"]`},
		{`{"index":true}`, index, `int_type at ["body","index"]`},
		{`{"index":"1"}`, index, `int_type at ["body","index"]`},
		{`{"favorite":false}`, favorite, ""},
		{`{"favorite":1}`, favorite, `bool_type at ["body","favorite"]`},
		{`{"deck_ids":["a","b"]}`, ids, ""},
		{`{"deck_ids":[]}`, ids, `too_short at ["body","deck_ids"]`},
		{`{"deck_ids":["a","b","c"]}`, ids, `too_long at ["body","deck_ids"]`},
		{`{"deck_ids":["a",2]}`, ids, `string_type at ["body","deck_ids",1]`},
		{`{"deck_ids":"a"}`, ids, `list_type at ["body","deck_ids"]`},
	} {
		if got := strings.Join(check(t, "application/json", item.text, item.read), "; "); got != item.want {
			t.Errorf("%s: %q, want %q", item.text, got, item.want)
		}
	}
	if got := check(t, "text/plain", `{"name":"a"}`, name); !reflect.DeepEqual(got, []string{`model_attributes_type at ["body"]`}) {
		t.Errorf("text/plain: %q", got)
	}
}

func TestJSONBodyValues(t *testing.T) {
	body, err := parseJSONBody("application/json; charset=utf-8",
		[]byte("\xef\xbb\xbf"+`{"index":-99999999999999999999,"parent_id":null,"name":"\ud83d\ude00","deck_ids":["b","a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := body.Int("index", AnyInt); got != math.MinInt {
		t.Errorf("index %d", got)
	}
	if !body.Has("parent_id") || body.Has("other") || body.OptionalString("parent_id", 1) != nil {
		t.Error("an explicit null must differ from an omitted field")
	}
	if got := body.String("name", 1); got != "\U0001f600" {
		t.Errorf("name %q", got)
	}
	if got := body.StringList("deck_ids", 1, 1000); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Errorf("deck_ids %v", got)
	}
	if err := body.Err(); err != nil {
		t.Error(err)
	}
}

func TestValidationResponseShape(t *testing.T) {
	body, _ := parseJSONBody("application/json", []byte(`{"name":"<b>"}`))
	body.String("name", 2)
	recorder := httptest.NewRecorder()
	writeError(recorder, httptest.NewRequest("POST", "/", nil), body.Err())
	const want = `{"detail":[{"type":"string_too_long","loc":["body","name"],` +
		`"msg":"String should have at most 2 characters","input":"<b>","ctx":{"max_length":2}}]}`
	if recorder.Code != 422 || recorder.Body.String() != want {
		t.Errorf("%d %s", recorder.Code, recorder.Body)
	}
}

func TestIntegerParameters(t *testing.T) {
	request := httptest.NewRequest("GET", "/?version=2&version=%203%20&bad=x&empty=", nil)
	request.SetPathValue("version_no", "4.0")
	if got, err := pathInt(request, "version_no"); got != 4 || err != nil {
		t.Errorf("path: %d, %v", got, err)
	}
	if got, err := queryInt(request, "version"); err != nil || got == nil || *got != 3 {
		t.Errorf("query: %v, %v", got, err)
	}
	if got, err := queryInt(request, "absent"); got != nil || err != nil {
		t.Errorf("absent: %v, %v", got, err)
	}
	for _, name := range []string{"bad", "empty"} {
		var invalid *validationError
		if _, err := queryInt(request, name); !errors.As(err, &invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestServeFile(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"index.html": "<p>home</p>", "data.unknown": "0123456789"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(name string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest("GET", "/v/deck/"+name, nil)
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		recorder := httptest.NewRecorder()
		if err := serveFile(recorder, request, filepath.Join(dir, name), ""); err != nil {
			writeError(recorder, request, err)
		}
		return recorder
	}
	first := get("index.html", nil)
	if first.Code != http.StatusOK || first.Body.String() != "<p>home</p>" ||
		first.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("index.html: %d %q %q", first.Code, first.Body, first.Header().Get("Content-Type"))
	}
	if again := get("index.html", map[string]string{"If-None-Match": first.Header().Get("ETag")}); again.Code != 200 {
		t.Errorf("a repeated read answered %d", again.Code)
	}
	part := get("data.unknown", map[string]string{"Range": "bytes=2-4"})
	if part.Code != http.StatusPartialContent || part.Body.String() != "234" ||
		part.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("range: %d %q %q", part.Code, part.Body, part.Header().Get("Content-Type"))
	}
	if got := get("missing", nil); got.Code != 404 {
		t.Errorf("missing file: %d", got.Code)
	}
}
