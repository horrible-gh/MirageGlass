// Package cli implements the mirageglass command.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"mirageglass/internal/config"
	"mirageglass/internal/httpapi"
	"mirageglass/internal/thumb"
)

// App is one invocation of the command.
type App struct {
	// BaseDir holds .env and storage/.
	BaseDir string
	// Environ replaces os.Environ() when it is not nil.
	Environ []string
	Assets  fs.FS
	Stdout  io.Writer
	Stderr  io.Writer
}

// Main runs the command for the current process and returns its exit code.
func Main(assets fs.FS) int {
	// The first signal starts a graceful stop. Restoring the default handling
	// right after it lets a second signal end the process at once.
	ctx, restore := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer restore()
	context.AfterFunc(ctx, restore)

	baseDir, err := config.ExecutableDir()
	if err == nil {
		app := &App{BaseDir: baseDir, Assets: assets, Stdout: os.Stdout, Stderr: os.Stderr}
		err = app.Run(ctx, os.Args[1:])
	}
	if err == nil {
		return 0
	}
	fmt.Fprintf(os.Stderr, "error: %s\n", describe(err))
	if doubleClicked(consoleState()) {
		fmt.Fprint(os.Stderr, "\nPress Enter to close.")
		bufio.NewReader(os.Stdin).ReadString('\n')
	}
	return 1
}

// doubleClicked reports whether the console window was opened for this process
// by a double click, so that it closes before anybody can read the error. A
// script can also start a process in a console of its own and must not be kept
// waiting, so the desktop shell has to be the parent.
func doubleClicked(interactive bool, processes int, parent string) bool {
	return interactive && processes == 1 && strings.EqualFold(parent, "explorer.exe")
}

// Run executes the arguments. Serving ends when the context does.
func (a *App) Run(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(a.Stdout, "MirageGlass "+config.Version)
		return nil
	}
	if len(args) > 0 {
		switch args[0] {
		case "token":
			return a.token(args[1:])
		case "set":
			return a.set(args[1:])
		}
	}
	return a.serve(ctx, args)
}

func (a *App) load() (*config.Settings, error) {
	return config.Load(config.Options{BaseDir: a.BaseDir, Environ: a.Environ})
}

func (a *App) token(args []string) error {
	replace := len(args) == 1 && args[0] == "--new"
	if len(args) > 0 && !replace {
		return fmt.Errorf("unknown argument %q.", args[len(args)-1])
	}
	settings, err := a.load()
	if err != nil {
		return err
	}
	if !replace {
		if settings.UploadToken == "" {
			return errors.New("there is no token yet.\nCreate it with: mirageglass token --new")
		}
		fmt.Fprintln(a.Stdout, settings.UploadToken)
		return nil
	}
	if err := settings.SaveToken(config.NewToken()); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "Token replaced (%s). Restart to apply.\n", settings.EnvFile)
	if settings.TokenFromEnvironment {
		fmt.Fprintf(a.Stdout, "The %s environment variable is set and overrides this token.\n", config.TokenKey)
	}
	return nil
}

func (a *App) set(args []string) error {
	if len(args) != 2 || args[0] != "port" {
		return errors.New("expected: mirageglass set port <number>")
	}
	port, err := parsePort(args[1], 1)
	if err != nil {
		return err
	}
	settings, err := a.load()
	if err != nil {
		return err
	}
	if err := settings.SavePort(port); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "Saved (%s). Restart to apply.\n", settings.EnvFile)
	return nil
}

func parsePort(raw string, lowest int) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || port < lowest || port > 65535 {
		return 0, fmt.Errorf("%q is not a port number (%d-65535).", raw, lowest)
	}
	return port, nil
}

func (a *App) serve(ctx context.Context, args []string) error {
	host, port, err := parseServeArgs(args)
	if err != nil {
		return err
	}
	settings, err := a.load()
	if err != nil {
		return err
	}
	if host != "" {
		settings.Host = host
	}
	if port >= 0 {
		settings.Port = port
	}

	// Take the port first: a second start must not change any file.
	listener, err := net.Listen("tcp", net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port)))
	if err != nil {
		return listenError(settings, port >= 0, err)
	}
	defer listener.Close()
	created, err := settings.EnsureToken()
	if err != nil {
		return err
	}
	server, err := httpapi.New(httpapi.Options{Settings: settings, Assets: a.Assets})
	if err != nil {
		return err
	}
	defer server.Close()

	fmt.Fprintln(a.Stdout, "MirageGlass "+config.Version)
	if created {
		fmt.Fprintf(a.Stdout, "Token created (%s)\n", settings.EnvFile)
	}
	if browser, ok := thumb.FindBrowser(settings); ok {
		fmt.Fprintf(a.Stdout, "Thumbnails: on (%s)\n", browser)
	} else {
		fmt.Fprintln(a.Stdout, "Thumbnails: off (Chrome, Chromium or Edge not found)")
	}
	actualPort := listener.Addr().(*net.TCPAddr).Port
	fmt.Fprintf(a.Stdout, "Listening on http://%s\n", net.JoinHostPort(settings.Host, strconv.Itoa(actualPort)))
	return server.Serve(ctx, listener)
}

// parseServeArgs returns an empty host and port -1 for options not given.
func parseServeArgs(args []string) (host string, port int, err error) {
	port = -1
	for index := 0; index < len(args); index++ {
		name, value, inline := strings.Cut(args[index], "=")
		if name != "--host" && name != "--port" {
			return "", 0, fmt.Errorf("unknown argument %q.", args[index])
		}
		if !inline && index+1 < len(args) {
			index++
			value = args[index]
		}
		if value == "" {
			return "", 0, fmt.Errorf("%s needs a value.", name)
		}
		if name == "--host" {
			host = value
		} else if port, err = parsePort(value, 0); err != nil {
			return "", 0, err
		}
	}
	return host, port, nil
}

func listenError(settings *config.Settings, fromOption bool, err error) error {
	if !portInUse(err) {
		return fmt.Errorf("cannot listen on %s port %d: %w", settings.Host, settings.Port, rootCause(err))
	}
	other := settings.Port + 100
	if other > 65535 {
		other = settings.Port - 100
	}
	// "set port" would have no effect while an option or a variable wins.
	change := fmt.Sprintf("mirageglass set port %d", other)
	if fromOption {
		change = fmt.Sprintf("mirageglass --port %d", other)
	} else if settings.PortFromEnvironment {
		change = fmt.Sprintf("%s=%d", config.PortKey, other)
	}
	return fmt.Errorf("port %d is already in use.\nChange it with: %s", settings.Port, change)
}

func portInUse(err error) bool {
	const windowsAddressInUse = syscall.Errno(10048)
	return errors.Is(err, syscall.EADDRINUSE) ||
		(runtime.GOOS == "windows" && errors.Is(err, windowsAddressInUse))
}

func rootCause(err error) error {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return err
		}
		err = inner
	}
}

// describe turns an error into what the user reads after "error: ".
func describe(err error) string {
	var folder *config.FolderError
	if errors.As(err, &folder) {
		advice := "Make the folder writable or move mirageglass to another folder."
		if folder.Configured {
			advice = "Make the folder writable or change MIRAGEGLASS_STORAGE."
		}
		return fmt.Sprintf("cannot write to %s (%v).\n%s", folder.Dir, rootCause(folder.Err), advice)
	}
	return err.Error()
}
