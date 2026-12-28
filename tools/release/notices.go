package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Pages copied from other projects are embedded as files, not as Go modules, so
// their license texts are kept here.
//
//go:embed licenses
var pageLicenses embed.FS

var embeddedPages = []struct {
	title string
	// pages are the repository files that the notice is for.
	pages    []string
	licenses []string
}{
	{
		title:    "Swagger UI (OAuth2 redirect page)",
		pages:    []string{"internal/httpapi/docs-oauth2-redirect.html"},
		licenses: []string{"swagger-ui-LICENSE.txt", "swagger-ui-NOTICE.txt"},
	},
	{
		title:    "FastAPI (API documentation pages and specification)",
		pages:    []string{"internal/httpapi/docs.html", "internal/httpapi/redoc.html", "internal/httpapi/openapi.json"},
		licenses: []string{"fastapi-LICENSE.txt"},
	},
}

// licenseName matches names such as LICENSE, LICENSE-GO, SQLITE-LICENSE,
// COPYING, NOTICE and PATENTS.
var licenseName = regexp.MustCompile(`(?i)(^|[-_.])(licen[sc]es?|copying|copyright|notice|patents)([-_.]|$)`)

func isLicenseFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".go", ".s", ".c", ".h":
		return false
	}
	return licenseName.MatchString(name)
}

type listedPackage struct {
	Dir      string
	Standard bool
	Module   *struct {
		Path, Version, Dir string
		Main               bool
	}
}

// module is a module of which at least one package is in an executable.
type module struct {
	path, version, dir string
	// folders are the folders of those packages.
	folders map[string]bool
}

// linkedModules asks the go command which packages each executable contains.
// Modules that only tests or tools use are therefore not listed.
func linkedModules(root string, selected []target) ([]*module, error) {
	modules := map[string]*module{}
	for _, t := range selected {
		output, err := goOutput(root, t.environ(), "list", "-deps", "-json=Dir,Standard,Module", ".")
		if err != nil {
			return nil, err
		}
		for decoder := json.NewDecoder(bytes.NewReader(output)); ; {
			var p listedPackage
			if err := decoder.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if p.Standard || p.Module == nil || p.Module.Main {
				continue
			}
			m := modules[p.Module.Path]
			if m == nil {
				m = &module{path: p.Module.Path, version: p.Module.Version, dir: p.Module.Dir, folders: map[string]bool{}}
				modules[p.Module.Path] = m
			}
			m.folders[p.Dir] = true
		}
	}
	list := []*module{}
	for _, path := range slices.Sorted(maps.Keys(modules)) {
		list = append(list, modules[path])
	}
	return list, nil
}

// licenseFiles returns the license files of the module root and of every folder
// between it and a linked package, as paths relative to the root.
func (m *module) licenseFiles() ([]string, error) {
	folders := map[string]bool{".": true}
	for dir := range m.folders {
		relative, err := filepath.Rel(m.dir, dir)
		if err != nil {
			return nil, err
		}
		for ; relative != "."; relative = filepath.Dir(relative) {
			folders[relative] = true
		}
	}
	found := []string{}
	for folder := range folders {
		entries, err := os.ReadDir(filepath.Join(m.dir, folder))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := filepath.Join(folder, entry.Name())
			switch {
			case !isLicenseFile(entry.Name()):
			case entry.Type().IsRegular():
				found = append(found, name)
			case entry.IsDir():
				err := filepath.WalkDir(filepath.Join(m.dir, name), func(path string, item fs.DirEntry, err error) error {
					if err != nil || !item.Type().IsRegular() {
						return err
					}
					relative, err := filepath.Rel(m.dir, path)
					found = append(found, relative)
					return err
				})
				if err != nil {
					return nil, err
				}
			}
		}
	}
	slices.Sort(found)
	return slices.Compact(found), nil
}

type notices struct{ bytes.Buffer }

func (n *notices) section(title string) {
	rule := strings.Repeat("=", 78)
	fmt.Fprintf(n, "\n%s\n%s\n%s\n", rule, title, rule)
}

func (n *notices) file(name string, text []byte) {
	fmt.Fprintf(n, "\n--- %s ---\n\n%s\n", name, strings.TrimRight(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n"))
}

// thirdPartyNotices builds the notice text for the executables of the targets.
// It fails rather than leaving out a license it cannot find.
func thirdPartyNotices(root string, selected []target) ([]byte, error) {
	var out notices
	out.WriteString("THIRD-PARTY NOTICES\n\nThe MirageGlass executables contain the software listed below.\n")

	output, err := goOutput(root, nil, "env", "GOROOT", "GOVERSION")
	if err != nil {
		return nil, err
	}
	goroot, version, ok := strings.Cut(strings.TrimSpace(string(output)), "\n")
	if !ok {
		return nil, fmt.Errorf("unexpected output of go env: %q", output)
	}
	goroot, version = strings.TrimSpace(goroot), strings.TrimSpace(version)
	out.section("Go standard library and runtime (" + version + ")")
	for _, name := range []string{"LICENSE", "PATENTS"} {
		text, err := os.ReadFile(filepath.Join(goroot, name))
		if errors.Is(err, fs.ErrNotExist) && name == "PATENTS" {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("the Go license is missing, build with a distribution from https://go.dev/dl/: %w", err)
		}
		out.file(name, text)
	}

	modules, err := linkedModules(root, selected)
	if err != nil {
		return nil, err
	}
	for _, m := range modules {
		files, err := m.licenseFiles()
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("no license file in %s %s", m.path, m.version)
		}
		out.section(m.path + " " + m.version)
		for _, name := range files {
			text, err := os.ReadFile(filepath.Join(m.dir, name))
			if err != nil {
				return nil, err
			}
			out.file(filepath.ToSlash(name), text)
		}
	}

	for _, entry := range embeddedPages {
		if !anyExists(root, entry.pages) {
			continue
		}
		out.section(entry.title)
		for _, name := range entry.licenses {
			text, err := pageLicenses.ReadFile("licenses/" + name)
			if err != nil {
				return nil, err
			}
			out.file(name, text)
		}
	}
	return out.Bytes(), nil
}

func anyExists(root string, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		return err == nil
	})
}
