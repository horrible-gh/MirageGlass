// Package upgrade tests that data stored by the Python server keeps working.
package upgrade

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"mirageglass/internal/testkit"
)

// Answer is the part of a response that clients can rely on.
type Answer struct {
	Status             int      `json:"status"`
	ContentType        string   `json:"content_type,omitempty"`
	CacheControl       string   `json:"cache_control,omitempty"`
	ContentDisposition string   `json:"content_disposition,omitempty"`
	Location           string   `json:"location,omitempty"`
	Cookies            []string `json:"cookies,omitempty"`
	// Body is the JSON value, the contents of an archive by file name, or the
	// text of anything else.
	Body any `json:"body,omitempty"`
}

// Get requests a path and returns the answer.
func Get(t testing.TB, client *testkit.Client, path string) Answer {
	t.Helper()
	return NewAnswer(t, client.Get(t, path))
}

// NewAnswer keeps the comparable part of a response.
func NewAnswer(t testing.TB, response *testkit.Response) Answer {
	t.Helper()
	header := response.Header
	answer := Answer{
		Status:             response.Status,
		ContentType:        header.Get("Content-Type"),
		CacheControl:       header.Get("Cache-Control"),
		ContentDisposition: header.Get("Content-Disposition"),
		Location:           header.Get("Location"),
		Cookies:            header.Values("Set-Cookie"),
	}
	switch {
	case len(response.Body) == 0:
	case answer.ContentType == "application/json":
		// UseNumber keeps 1 and 1.0 apart.
		decoder := json.NewDecoder(bytes.NewReader(response.Body))
		decoder.UseNumber()
		if err := decoder.Decode(&answer.Body); err != nil {
			t.Fatalf("invalid JSON %q: %v", response.Body, err)
		}
	case answer.ContentType == "application/zip" && answer.Status == http.StatusOK:
		answer.Body = archiveContents(t, response.Body)
	case utf8.Valid(response.Body):
		answer.Body = string(response.Body)
	default:
		answer.Body = fmt.Sprintf("%x", response.Body)
	}
	return answer
}

func archiveContents(t testing.TB, data []byte) map[string]any {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	contents := map[string]any{}
	for _, file := range archive.File {
		source, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(source)
		source.Close()
		if err != nil {
			t.Fatal(err)
		}
		contents[file.Name] = string(content)
	}
	return contents
}

// Plain converts a value to what its JSON form decodes to, so that an answer
// from a server and one from a file can be compared.
func Plain(t testing.TB, value any) any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(t, data)
}

// Parse decodes JSON and keeps numbers as they are written.
func Parse(t testing.TB, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("invalid JSON %q: %v", data, err)
	}
	return value
}

// Difference is one place where two answers differ.
type Difference struct {
	// Field is a path such as "body.items[0].name".
	Field     string
	Want, Got string
}

func (d Difference) String() string {
	return fmt.Sprintf("%s: want %s, got %s", d.Field, d.Want, d.Got)
}

// Differences compares two values returned by Plain or Parse.
func Differences(want, got any) []Difference { return differences("", want, got) }

const absent = "nothing"

func differences(field string, want, got any) []Difference {
	switch want := want.(type) {
	case map[string]any:
		got, ok := got.(map[string]any)
		if !ok {
			break
		}
		names := maps.Clone(want)
		maps.Copy(names, got)
		var found []Difference
		for _, name := range slices.Sorted(maps.Keys(names)) {
			inner := strings.TrimPrefix(field+"."+name, ".")
			left, wanted := want[name]
			right, present := got[name]
			switch {
			case !present:
				found = append(found, Difference{inner, show(left), absent})
			case !wanted:
				found = append(found, Difference{inner, absent, show(right)})
			default:
				found = append(found, differences(inner, left, right)...)
			}
		}
		return found
	case []any:
		got, ok := got.([]any)
		if !ok || len(got) != len(want) {
			break
		}
		var found []Difference
		for index := range want {
			found = append(found, differences(fmt.Sprintf("%s[%d]", field, index), want[index], got[index])...)
		}
		return found
	}
	if reflect.DeepEqual(want, got) {
		return nil
	}
	return []Difference{{field, show(want), show(got)}}
}

func show(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	const limit = 300
	if len(data) > limit {
		return string(data[:limit]) + "..."
	}
	return string(data)
}
