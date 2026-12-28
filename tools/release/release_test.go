package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectTargets(t *testing.T) {
	both, err := selectTargets("")
	if err != nil || len(both) != 2 {
		t.Fatalf("default targets %v, %v", both, err)
	}
	one, err := selectTargets("windows/amd64")
	if err != nil || len(one) != 1 || one[0].executable() != "mirageglass.exe" {
		t.Fatalf("windows target %v, %v", one, err)
	}
	for _, name := range []string{"linux", "linux/arm64", "darwin/amd64"} {
		if _, err := selectTargets(name); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
	if err := run([]string{"extra"}, io.Discard, io.Discard); err == nil {
		t.Error("an extra argument was accepted")
	}
}

func TestLicenseFileNames(t *testing.T) {
	for _, name := range []string{
		"LICENSE", "LICENSE.md", "LICENCE", "LICENSE-GO", "LICENSE-3RD-PARTY.md",
		"SQLITE-LICENSE", "COPYING", "NOTICE", "PATENTS", "licenses",
	} {
		if !isLicenseFile(name) {
			t.Errorf("%s is not taken as a license", name)
		}
	}
	for _, name := range []string{"license.go", "README.md", "go.mod", "noticeboard.txt"} {
		if isLicenseFile(name) {
			t.Errorf("%s is taken as a license", name)
		}
	}
}

func TestCheckLeavesNothingBehind(t *testing.T) {
	if testing.Short() {
		t.Skip("builds every dependency for two systems")
	}
	folder := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, folder)
	}
	var output bytes.Buffer
	if err := run([]string{"-check"}, &output, &output); err != nil {
		t.Fatalf("%v\n%s", err, output.String())
	}
	for _, want := range []string{"linux/amd64: ok", "windows/amd64: ok"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("output %q lacks %q", output.String(), want)
		}
	}
	left, err := filepath.Glob(filepath.Join(folder, "mirageglass-check-*"))
	if err != nil || len(left) != 0 {
		t.Errorf("left behind %v, %v", left, err)
	}
}

func TestReleaseFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("builds every dependency for two systems")
	}
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	output := t.TempDir()
	if err := release(root, output, targets, io.Discard); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	notices := string(read(noticesName))
	checksums := ""
	for _, target := range targets {
		checksums += fmt.Sprintf("%x  %s\n", sha256.Sum256(read(target.executable())), target.executable())
		info, err := buildinfo.ReadFile(filepath.Join(output, target.executable()))
		if err != nil {
			t.Fatal(err)
		}
		if len(info.Deps) == 0 {
			t.Fatalf("%s: no modules recorded", target)
		}
		for _, dependency := range info.Deps {
			if !strings.Contains(notices, "\n"+dependency.Path+" "+dependency.Version+"\n") {
				t.Errorf("%s: no notice for %s %s", target, dependency.Path, dependency.Version)
			}
		}
		if err := verify(filepath.Join(output, target.executable()), other(target)); err == nil {
			t.Errorf("%s passed as %s", target, other(target))
		}
	}
	if got := string(read(checksumsName)); got != checksums {
		t.Errorf("checksums\n%s\nwant\n%s", got, checksums)
	}
	for _, want := range []string{"Go standard library", "Swagger UI", "FastAPI", "modernc.org/sqlite"} {
		if !strings.Contains(notices, want) {
			t.Errorf("notices lack %q", want)
		}
	}

	// A later run for one target must not keep the other executable around.
	if err := release(root, output, targets[:1], io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(output, targets[1].executable())); !os.IsNotExist(err) {
		t.Errorf("the stale %s stayed: %v", targets[1].executable(), err)
	}
}

func other(t target) target {
	if t.os == targets[0].os {
		return targets[1]
	}
	return targets[0]
}
