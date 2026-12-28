// Package config reads the MIRAGEGLASS_* settings from the process environment
// and from the .env file next to the executable.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"
)

// Version is shared by --version, the start-up banner and /api/v1/help.
var Version = "0.1.0"

const (
	TokenKey = "MIRAGEGLASS_TOKEN"
	PortKey  = "MIRAGEGLASS_PORT"

	storageKey = "MIRAGEGLASS_STORAGE"
	// The name comes from uvicorn, so existing deployments keep their value.
	proxiesKey = "FORWARDED_ALLOW_IPS"

	defaultHost    = "127.0.0.1"
	defaultPort    = 8100
	maxPort        = 65535
	defaultProxies = "127.0.0.1,::1"
)

// Options selects where the settings come from.
type Options struct {
	// BaseDir holds .env and, unless MIRAGEGLASS_STORAGE says otherwise, storage/.
	BaseDir string
	// Environ replaces os.Environ() when it is not nil.
	Environ []string
}

// Settings are read once at start-up.
type Settings struct {
	BaseDir    string
	EnvFile    string
	StorageDir string
	DBPath     string

	Host string
	Port int

	UploadToken              string
	MaxZipBytes              int64
	MaxEntries               int64
	MaxTotalBytes            int64
	MaxEntryBytes            int64
	CaptureWidth             int64
	CaptureHeight            int64
	CaptureTimeoutMS         int64
	Browser                  string
	ConsoleWriteEnabled      bool
	ConsoleSessionTTLSeconds int64
	// TrustedProxies lists the addresses and networks of the proxies that may
	// report the scheme of a request, or is "*" for every peer.
	TrustedProxies string

	// TokenFromEnvironment and PortFromEnvironment report that the process
	// environment, not .env, decides the value.
	TokenFromEnvironment bool
	PortFromEnvironment  bool

	storageConfigured bool
	values            environment
}

// ExecutableDir returns the folder that holds the running executable.
func ExecutableDir() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Dir(path), nil
}

// Load reads .env and the environment. It never writes anything.
func Load(options Options) (*Settings, error) {
	baseDir, err := filepath.Abs(options.BaseDir)
	if err != nil {
		return nil, err
	}
	environ := options.Environ
	if environ == nil {
		environ = os.Environ()
	}
	envFile := filepath.Join(baseDir, ".env")
	text, err := readEnvFile(envFile)
	if err != nil {
		return nil, err
	}

	exported := newEnvironment(environ)
	values := exported.withDefaults(fileEnvironment(text, exported))

	settings := &Settings{
		BaseDir:             baseDir,
		EnvFile:             envFile,
		Host:                defaultHost,
		Port:                defaultPort,
		Browser:             values.get("MIRAGEGLASS_BROWSER"),
		MaxZipBytes:         values.integer("MIRAGEGLASS_MAX_ZIP_BYTES", 200*1024*1024),
		MaxEntries:          values.integer("MIRAGEGLASS_MAX_ENTRIES", 5000),
		MaxTotalBytes:       values.integer("MIRAGEGLASS_MAX_TOTAL_BYTES", 500*1024*1024),
		MaxEntryBytes:       values.integer("MIRAGEGLASS_MAX_ENTRY_BYTES", 100*1024*1024),
		CaptureWidth:        values.integer("MIRAGEGLASS_CAPTURE_WIDTH", 1280),
		CaptureHeight:       values.integer("MIRAGEGLASS_CAPTURE_HEIGHT", 800),
		CaptureTimeoutMS:    values.integer("MIRAGEGLASS_CAPTURE_TIMEOUT_MS", 20000),
		ConsoleWriteEnabled: values.boolean("MIRAGEGLASS_CONSOLE_WRITE", true),
		ConsoleSessionTTLSeconds: max(
			60, values.integer("MIRAGEGLASS_CONSOLE_SESSION_TTL_SECONDS", 3600),
		),
		TrustedProxies:      defaultProxies,
		PortFromEnvironment: exported.has(PortKey),
		values:              values,
	}
	if host := values.get("MIRAGEGLASS_HOST"); host != "" {
		settings.Host = host
	}
	if port := values.integer(PortKey, defaultPort); port >= 0 && port <= maxPort {
		settings.Port = int(port)
	}
	// An empty list is a valid choice: it trusts no proxy.
	if values.has(proxiesKey) {
		settings.TrustedProxies = values.get(proxiesKey)
	}

	// An exported but blank token does not hide a token already saved in .env:
	// replacing that saved token would break every client that uses it.
	settings.UploadToken = exported.get(TokenKey)
	settings.TokenFromEnvironment = !isBlank(settings.UploadToken)
	if !settings.TokenFromEnvironment {
		settings.UploadToken = fileEnvironment(text, exported.without(TokenKey)).get(TokenKey)
	}
	if isBlank(settings.UploadToken) {
		settings.UploadToken = ""
	}

	// Relative locations follow the base folder so that the working directory
	// never decides where data is stored.
	storage := values.get(storageKey)
	settings.storageConfigured = storage != ""
	if storage == "" {
		storage = "storage"
	}
	if !filepath.IsAbs(storage) {
		storage = filepath.Join(baseDir, storage)
	}
	settings.StorageDir = filepath.Clean(storage)
	settings.DBPath = filepath.Join(settings.StorageDir, "mirageglass.db")
	return settings, nil
}

// Getenv returns a variable from the environment or, failing that, from .env.
func (s *Settings) Getenv(name string) string { return s.values.get(name) }

func (s *Settings) DecksDir() string { return filepath.Join(s.StorageDir, "decks") }

func (s *Settings) TmpDir() string { return filepath.Join(s.StorageDir, "tmp") }

// EnsureToken creates and saves a token when none is configured. It reports
// whether it did. An existing .env keeps its content but becomes private.
func (s *Settings) EnsureToken() (bool, error) {
	if s.UploadToken != "" {
		makePrivate(s.EnvFile)
		return false, nil
	}
	token := NewToken()
	if err := s.SaveToken(token); err != nil {
		return false, err
	}
	s.UploadToken = token
	return true, nil
}

// SaveToken stores a token in .env without touching its other lines.
func (s *Settings) SaveToken(token string) error { return s.save(TokenKey, token) }

// SavePort stores the port in .env without touching its other lines.
func (s *Settings) SavePort(port int) error { return s.save(PortKey, strconv.Itoa(port)) }

func (s *Settings) save(key, value string) error {
	text, err := readEnvFile(s.EnvFile)
	if err != nil {
		return err
	}
	if err := writeEnvFile(s.EnvFile, setEnvValue(text, key, value)); err != nil {
		return &FolderError{Dir: s.BaseDir, Err: err}
	}
	return nil
}

// FolderError reports a folder MirageGlass cannot write to.
type FolderError struct {
	Dir string
	// Configured is true when MIRAGEGLASS_STORAGE chose the folder.
	Configured bool
	Err        error
}

func (e *FolderError) Error() string { return fmt.Sprintf("cannot write to %s: %v", e.Dir, e.Err) }

func (e *FolderError) Unwrap() error { return e.Err }

// EnsureDirs creates the storage folders and confirms that they are writable.
func (s *Settings) EnsureDirs() error {
	fail := func(err error) error {
		dir := s.BaseDir
		if s.storageConfigured {
			dir = s.StorageDir
		}
		return &FolderError{Dir: dir, Configured: s.storageConfigured, Err: err}
	}
	for _, dir := range []string{s.DecksDir(), s.TmpDir()} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return fail(err)
		}
	}
	for _, dir := range []string{s.StorageDir, s.DecksDir(), s.TmpDir()} {
		probe, err := os.CreateTemp(dir, ".write-check-*")
		if err != nil {
			return fail(err)
		}
		probe.Close()
		if err := os.Remove(probe.Name()); err != nil {
			return fail(err)
		}
	}
	file, err := os.OpenFile(s.DBPath, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fail(err)
	}
	return file.Close()
}

// environment maps variable names to values. Names ignore case on Windows,
// where the operating system does the same.
type environment map[string]string

var namesIgnoreCase = runtime.GOOS == "windows"

func envName(name string) string {
	if namesIgnoreCase {
		return strings.ToUpper(name)
	}
	return name
}

func newEnvironment(environ []string) environment {
	values := environment{}
	for _, entry := range environ {
		if name, value, ok := strings.Cut(entry, "="); ok && name != "" {
			values[envName(name)] = value
		}
	}
	return values
}

func (e environment) has(name string) bool {
	_, ok := e[envName(name)]
	return ok
}

func (e environment) get(name string) string { return e[envName(name)] }

func (e environment) without(name string) environment {
	copied := environment{}
	for key, value := range e {
		if key != envName(name) {
			copied[key] = value
		}
	}
	return copied
}

// withDefaults adds .env values for the names the environment does not define.
func (e environment) withDefaults(file environment) environment {
	merged := environment{}
	maps.Copy(merged, file)
	maps.Copy(merged, e)
	return merged
}

func (e environment) integer(name string, fallback int64) int64 {
	if value, ok := ParseInt(e.get(name)); ok {
		return value
	}
	return fallback
}

func (e environment) boolean(name string, fallback bool) bool {
	switch strings.ToLower(strings.TrimFunc(e.get(name), isSpace)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}

// ParseInt accepts what Python's int() accepts for a decimal string:
// surrounding whitespace, a sign, any Unicode decimal digits and single
// underscores between digits. Values beyond 64 bits are clamped.
func ParseInt(raw string) (int64, bool) {
	text := strings.TrimFunc(raw, isSpace)
	var digits strings.Builder
	if strings.HasPrefix(text, "-") || strings.HasPrefix(text, "+") {
		digits.WriteByte(text[0])
		text = text[1:]
	}
	previousDigit := false
	for _, char := range text {
		if char == '_' {
			if !previousDigit {
				return 0, false
			}
			previousDigit = false
			continue
		}
		digit, ok := decimalDigit(char)
		if !ok {
			return 0, false
		}
		digits.WriteByte(byte('0' + digit))
		previousDigit = true
	}
	if !previousDigit {
		return 0, false
	}
	value, err := strconv.ParseInt(digits.String(), 10, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return value, true
}

// decimalDigit relies on every Unicode decimal digit block being ten
// consecutive code points that start at zero.
func decimalDigit(char rune) (int, bool) {
	if char >= '0' && char <= '9' {
		return int(char - '0'), true
	}
	if char < 0x80 || !unicode.Is(unicode.Nd, char) {
		return 0, false
	}
	run := 0
	for unicode.Is(unicode.Nd, char-rune(run)-1) {
		run++
	}
	return run % 10, true
}

func isBlank(value string) bool { return strings.TrimFunc(value, isSpace) == "" }
