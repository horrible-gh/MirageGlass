package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"

	"mirageglass/internal/testkit"
)

// launchVariable turns a copy of the test executable into a program that starts
// the executable it names in a new console.
const launchVariable = "CONSOLE_TEST_LAUNCH"

const (
	launchFailed = 10 + iota
	launchEnded
	launchWaits
)

func TestMain(m *testing.M) {
	if target := os.Getenv(launchVariable); target != "" {
		os.Exit(launchInNewConsole(target))
	}
	os.Exit(m.Run())
}

// launchInNewConsole starts the target with an invalid option. It does not use
// os/exec, which always redirects the input and thereby hides the console.
func launchInNewConsole(target string) int {
	const createNewConsole = 0x10
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, err)
		return launchFailed
	}
	commandLine, err := syscall.UTF16PtrFromString(`"` + target + `" --port x`)
	if err != nil {
		return fail(err)
	}
	startup := syscall.StartupInfo{Flags: syscall.STARTF_USESHOWWINDOW, ShowWindow: syscall.SW_HIDE}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var process syscall.ProcessInformation
	if err := syscall.CreateProcess(nil, commandLine, nil, nil, false, createNewConsole, nil, nil, &startup, &process); err != nil {
		return fail(err)
	}
	defer syscall.CloseHandle(process.Process)
	defer syscall.CloseHandle(process.Thread)
	event, err := syscall.WaitForSingleObject(process.Process, 10_000)
	if err != nil {
		return fail(err)
	}
	if event != syscall.WAIT_TIMEOUT {
		return launchEnded
	}
	if err := syscall.TerminateProcess(process.Process, 1); err != nil {
		return fail(err)
	}
	syscall.WaitForSingleObject(process.Process, 10_000)
	return launchWaits
}

func TestOnlyADoubleClickWaitsForEnter(t *testing.T) {
	installed := testkit.Install(t, testkit.Build(t), t.TempDir())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	// The desktop shell and a script both give the program its own console.
	for name, want := range map[string]int{"explorer.exe": launchWaits, "script.exe": launchEnded} {
		launcher := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(launcher, image, 0o755); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(launcher)
		command.Env = append(os.Environ(), launchVariable+"="+installed)
		text, err := command.CombinedOutput()
		if command.ProcessState == nil {
			t.Fatal(err)
		}
		if got := command.ProcessState.ExitCode(); got != want {
			t.Errorf("started by %s: result %d, want %d\n%s", name, got, want, text)
		}
	}
}
