// Command release builds the MirageGlass executables for distribution.
//
//	go run ./tools/release                        both executables into dist/
//	go run ./tools/release -target linux/amd64    one of them
//	go run ./tools/release -check                 build, verify and discard
//
// A release build writes the executables, SHA256SUMS and THIRD_PARTY_NOTICES.
package main

import (
	"crypto/sha256"
	"debug/elf"
	"debug/pe"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	outputFolder  = "dist"
	checksumsName = "SHA256SUMS"
	noticesName   = "THIRD_PARTY_NOTICES"
)

type target struct{ os, arch string }

func (t target) String() string { return t.os + "/" + t.arch }

// executable is the file name of the build, which is unique among the targets.
func (t target) executable() string {
	if t.os == "windows" {
		return "mirageglass.exe"
	}
	return "mirageglass"
}

// environ makes the build independent of a C compiler and of the settings of
// the machine that builds.
func (t target) environ() []string {
	return append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.os, "GOARCH="+t.arch, "GOAMD64=v1")
}

var targets = []target{{"linux", "amd64"}, {"windows", "amd64"}}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(os.Stderr, "release: %v\n", err)
		}
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("release", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("target", "", "linux/amd64 or windows/amd64; both when omitted")
	check := flags.Bool("check", false, "build into a temporary folder, verify the format and delete")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unknown argument %q", flags.Arg(0))
	}
	selected, err := selectTargets(*name)
	if err != nil {
		return err
	}
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	if !*check {
		return release(root, filepath.Join(root, outputFolder), selected, stdout)
	}
	folder, err := os.MkdirTemp("", "mirageglass-check-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	for _, t := range selected {
		if _, err := build(root, folder, t); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: ok\n", t)
	}
	return nil
}

func selectTargets(name string) ([]target, error) {
	if name == "" {
		return targets, nil
	}
	for _, t := range targets {
		if t.String() == name {
			return []target{t}, nil
		}
	}
	return nil, fmt.Errorf("unknown target %q (linux/amd64 or windows/amd64)", name)
}

// release replaces what an earlier run left in the output folder, so that the
// checksums and notices always describe the executables next to them.
func release(root, output string, selected []target, stdout io.Writer) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	stale := []string{checksumsName, noticesName}
	for _, t := range targets {
		stale = append(stale, t.executable())
	}
	for _, name := range stale {
		if err := os.Remove(filepath.Join(output, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	var checksums strings.Builder
	for _, t := range selected {
		path, err := build(root, output, t)
		if err != nil {
			return err
		}
		sum, err := hashFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&checksums, "%s  %s\n", sum, t.executable())
		fmt.Fprintf(stdout, "%s: %s\n", t, path)
	}
	notices, err := thirdPartyNotices(root, selected)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(output, noticesName), notices, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(output, checksumsName), []byte(checksums.String()), 0o644)
}

// build compiles one executable into the folder and verifies its format.
func build(root, folder string, t target) (string, error) {
	path := filepath.Join(folder, t.executable())
	command := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", path, ".")
	command.Dir = root
	command.Env = t.environ()
	if text, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w\n%s", t, err, text)
	}
	if err := verify(path, t); err != nil {
		return "", fmt.Errorf("verify %s: %w", t, err)
	}
	return path, nil
}

// verify checks that the file is an executable for the target.
func verify(path string, t target) error {
	switch t.os {
	case "linux":
		file, err := elf.Open(path)
		if err != nil {
			return fmt.Errorf("not an ELF file: %w", err)
		}
		defer file.Close()
		if file.Class != elf.ELFCLASS64 || file.Machine != elf.EM_X86_64 {
			return fmt.Errorf("ELF %v %v is not amd64", file.Class, file.Machine)
		}
		for _, program := range file.Progs {
			if program.Type == elf.PT_INTERP {
				return errors.New("the executable is dynamically linked")
			}
		}
		return nil
	case "windows":
		file, err := pe.Open(path)
		if err != nil {
			return fmt.Errorf("not a PE file: %w", err)
		}
		defer file.Close()
		if file.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
			return fmt.Errorf("PE machine %#x is not amd64", file.Machine)
		}
		header, ok := file.OptionalHeader.(*pe.OptionalHeader64)
		if !ok || header.Subsystem != pe.IMAGE_SUBSYSTEM_WINDOWS_CUI {
			return errors.New("not a 64-bit console executable")
		}
		return nil
	}
	return fmt.Errorf("unknown system %q", t.os)
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// goOutput runs the go command in the folder and returns its standard output.
func goOutput(folder string, environ []string, args ...string) ([]byte, error) {
	command := exec.Command("go", args...)
	command.Dir = folder
	command.Env = environ
	var errorText strings.Builder
	command.Stderr = &errorText
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, errorText.String())
	}
	return output, nil
}

func moduleRoot() (string, error) {
	output, err := goOutput("", nil, "env", "GOMOD")
	if err != nil {
		return "", err
	}
	file := strings.TrimSpace(string(output))
	if filepath.Base(file) != "go.mod" {
		return "", errors.New("run this inside the MirageGlass repository")
	}
	return filepath.Dir(file), nil
}
