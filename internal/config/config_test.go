package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func load(t *testing.T, dir string, environ ...string) *Settings {
	t.Helper()
	settings, err := Load(Options{BaseDir: dir, Environ: append([]string{}, environ...)})
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func writeEnv(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readEnv(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEnvFileIsLoadedWhenNothingIsExported(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if errors.Is(err, fs.ErrNotExist) {
		// Some runners copy the source without its .env files.
		t.Log(".env.example is missing here, so a text of the same format takes its place")
		example, err = []byte("# Comment\nMIRAGEGLASS_TOKEN=change-me\n\n# MIRAGEGLASS_STORAGE=C:/storage\nMIRAGEGLASS_MAX_ENTRIES=5000\n"), nil
	}
	if err != nil {
		t.Fatal(err)
	}
	settings := load(t, writeEnv(t, string(example)))
	if settings.UploadToken != "change-me" || settings.TokenFromEnvironment {
		t.Fatalf("token %q, from environment %v", settings.UploadToken, settings.TokenFromEnvironment)
	}
}

func TestExportedVariableBeatsEnvFile(t *testing.T) {
	dir := writeEnv(t, "MIRAGEGLASS_TOKEN=saved\nMIRAGEGLASS_PORT=9000\nMIRAGEGLASS_HOST=0.0.0.0\n")
	settings := load(t, dir, "MIRAGEGLASS_TOKEN=exported-wins", "MIRAGEGLASS_PORT=9001")
	if settings.UploadToken != "exported-wins" || !settings.TokenFromEnvironment {
		t.Fatalf("token %q", settings.UploadToken)
	}
	if settings.Port != 9001 || settings.Host != "0.0.0.0" {
		t.Fatalf("listening on %s:%d", settings.Host, settings.Port)
	}
}

func TestDefaults(t *testing.T) {
	dir := t.TempDir()
	s := load(t, dir)
	numbers := map[string][2]int64{
		"port":            {int64(s.Port), 8100},
		"zip bytes":       {s.MaxZipBytes, 200 * 1024 * 1024},
		"entries":         {s.MaxEntries, 5000},
		"total bytes":     {s.MaxTotalBytes, 500 * 1024 * 1024},
		"entry bytes":     {s.MaxEntryBytes, 100 * 1024 * 1024},
		"capture width":   {s.CaptureWidth, 1280},
		"capture height":  {s.CaptureHeight, 800},
		"capture timeout": {s.CaptureTimeoutMS, 20000},
		"session TTL":     {s.ConsoleSessionTTLSeconds, 3600},
	}
	for name, pair := range numbers {
		if pair[0] != pair[1] {
			t.Errorf("%s = %d, want %d", name, pair[0], pair[1])
		}
	}
	if s.Host != "127.0.0.1" || !s.ConsoleWriteEnabled || s.UploadToken != "" {
		t.Errorf("unexpected defaults: %+v", s)
	}
	if s.StorageDir != filepath.Join(dir, "storage") || s.DBPath != filepath.Join(dir, "storage", "mirageglass.db") {
		t.Errorf("storage %s, database %s", s.StorageDir, s.DBPath)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Error("loading the settings wrote files")
	}
}

func TestInvalidValuesFallBackToDefaults(t *testing.T) {
	s := load(t, t.TempDir(),
		"MIRAGEGLASS_PORT=70000", "MIRAGEGLASS_MAX_ENTRIES=many", "MIRAGEGLASS_CAPTURE_WIDTH=",
		"MIRAGEGLASS_CAPTURE_HEIGHT= 1_000 ", "MIRAGEGLASS_CONSOLE_WRITE=maybe",
		"MIRAGEGLASS_CONSOLE_SESSION_TTL_SECONDS=5")
	if s.Port != 8100 || s.MaxEntries != 5000 || s.CaptureWidth != 1280 || s.CaptureHeight != 1000 ||
		!s.ConsoleWriteEnabled || s.ConsoleSessionTTLSeconds != 60 {
		t.Fatalf("unexpected settings: %+v", s)
	}
	for value, want := range map[string]bool{" OFF ": false, "0": false, "no": false, "Yes": true, "": true} {
		if got := load(t, t.TempDir(), "MIRAGEGLASS_CONSOLE_WRITE="+value).ConsoleWriteEnabled; got != want {
			t.Errorf("console write %q = %v", value, got)
		}
	}
}

func TestParseInt(t *testing.T) {
	valid := map[string]int64{
		"7": 7, " +7\n": 7, "-7": -7, "007": 7, "1_000": 1000, "\u0661\u0662": 12,
		"99999999999999999999": 1<<63 - 1,
	}
	for raw, want := range valid {
		if got, ok := ParseInt(raw); !ok || got != want {
			t.Errorf("ParseInt(%q) = %d, %v", raw, got, ok)
		}
	}
	for _, raw := range []string{"", " ", "-", "_1", "1_", "1__0", "1.0", "0x10", "1 0"} {
		if got, ok := ParseInt(raw); ok {
			t.Errorf("ParseInt(%q) = %d", raw, got)
		}
	}
}

func TestStorageFollowsTheBaseFolder(t *testing.T) {
	dir := t.TempDir()
	if got := load(t, dir, "MIRAGEGLASS_STORAGE=data").StorageDir; got != filepath.Join(dir, "data") {
		t.Errorf("relative storage resolved to %s", got)
	}
	if got := load(t, dir, "MIRAGEGLASS_STORAGE=").StorageDir; got != filepath.Join(dir, "storage") {
		t.Errorf("empty storage resolved to %s", got)
	}
	other := t.TempDir()
	if got := load(t, dir, "MIRAGEGLASS_STORAGE="+other).StorageDir; got != other {
		t.Errorf("absolute storage resolved to %s", got)
	}
}

func TestDotenvSyntax(t *testing.T) {
	text := strings.Join([]string{
		"# comment",
		"plain=value",
		"export exported=yes",
		"  spaced  =  padded value   # note",
		"hash=a#b",
		"empty=",
		"bare",
		`single='it\'s \n' # note`,
		`double="tab\tquote\" end"`,
		"multi=\"one\r\ntwo\"",
		"'quoted key'=1",
		`broken="unterminated`,
		"after=ok",
		"twice=1",
		"twice=2",
		"reference=${plain}-${missing:-fallback}-${missing}",
		"outside=${HOME_NAME}",
		"last=end",
	}, "\r\n")
	values := resolveEnv(text, environment{"HOME_NAME": "exported", "plain": "from environment"})
	want := map[string]string{
		"plain": "value", "exported": "yes", "spaced": "padded value", "hash": "a#b", "empty": "",
		"single": `it's \n`, "double": "tab\tquote\" end", "multi": "one\ntwo", "quoted key": "1",
		"after": "ok", "twice": "2", "reference": "from environment-fallback-", "outside": "exported",
		"last": "end",
	}
	for key, value := range want {
		if got := values[key]; !got.set || got.value != value {
			t.Errorf("%s = %q (set %v), want %q", key, got.value, got.set, value)
		}
	}
	if bare, ok := values["bare"]; !ok || bare.set {
		t.Error("a key without '=' must exist without a value")
	}
	if _, ok := values["broken"]; ok {
		t.Error("a malformed statement must be skipped")
	}
}

func TestSetEnvValueKeepsEverythingElse(t *testing.T) {
	cases := map[string][2]string{
		"empty file":        {"", "KEY=new\n"},
		"filled line":       {"# top\n\nKEY=old # why\nOTHER=1\n", "# top\n\nKEY=new # why\nOTHER=1\n"},
		"empty value":       {"A=1\nKEY=\nB=2", "A=1\nKEY=new\nB=2"},
		"no final newline":  {"A=1", "A=1\nKEY=new\n"},
		"CRLF":              {"A=1\r\nKEY=old\r\n\r\nB=2\r\n", "A=1\r\nKEY=new\r\n\r\nB=2\r\n"},
		"CRLF append":       {"A=1\r\n", "A=1\r\nKEY=new\r\n"},
		"export and quotes": {"export KEY=\"\"#note\n", "export KEY=\"new\"#note\n"},
		"no equals sign":    {"KEY#note\n", "KEY='new'#note\n"},
		"last one decides":  {"KEY=1\nKEY=\n", "KEY=1\nKEY=new\n"},
		"commented out":     {"# KEY=old\n", "# KEY=old\nKEY=new\n"},
	}
	for name, pair := range cases {
		got := setEnvValue(pair[0], "KEY", "new")
		if got != pair[1] {
			t.Errorf("%s: %q, want %q", name, got, pair[1])
		}
		if value := resolveEnv(got, nil)["KEY"].value; value != "new" {
			t.Errorf("%s: the saved value reads back as %q", name, value)
		}
	}
}

func TestMissingTokenIsCreatedAndSaved(t *testing.T) {
	for name, text := range map[string]string{
		"no value": "# mine\nMIRAGEGLASS_TOKEN=\nMIRAGEGLASS_PORT=9000 # port\n",
		"blank":    "# mine\nMIRAGEGLASS_TOKEN='  '\nMIRAGEGLASS_PORT=9000 # port\n",
	} {
		dir := writeEnv(t, text)
		settings := load(t, dir)
		created, err := settings.EnsureToken()
		if err != nil || !created || len(settings.UploadToken) != tokenLength {
			t.Fatalf("%s: created %v, token length %d, %v", name, created, len(settings.UploadToken), err)
		}
		saved := readEnv(t, dir)
		if !strings.HasPrefix(saved, "# mine\n") || !strings.HasSuffix(saved, "\nMIRAGEGLASS_PORT=9000 # port\n") {
			t.Errorf("%s: other lines changed: %q", name, saved)
		}
		again := load(t, dir)
		if again.UploadToken != settings.UploadToken {
			t.Errorf("%s: the saved token was not read back", name)
		}
		if created, err := again.EnsureToken(); created || err != nil || readEnv(t, dir) != saved {
			t.Errorf("%s: an existing token was replaced", name)
		}
	}
}

func TestExistingTokensAreKept(t *testing.T) {
	dir := t.TempDir()
	if created, err := load(t, dir, "MIRAGEGLASS_TOKEN=exported").EnsureToken(); created || err != nil {
		t.Fatalf("created %v, %v", created, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(err) {
		t.Error("a token from the environment was written to .env")
	}
	saved := writeEnv(t, "MIRAGEGLASS_TOKEN=saved\n")
	settings := load(t, saved, "MIRAGEGLASS_TOKEN=")
	if created, err := settings.EnsureToken(); created || err != nil || settings.UploadToken != "saved" {
		t.Errorf("a blank variable hid the saved token: %q, %v", settings.UploadToken, err)
	}
}

func TestEnvFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no owner-only file mode")
	}
	for name, dir := range map[string]string{"new": t.TempDir(), "existing": writeEnv(t, "A=1\n")} {
		if _, err := load(t, dir).EnsureToken(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(dir, ".env"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s .env has mode %o", name, info.Mode().Perm())
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: temporary files were left behind", name)
		}
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestExistingEnvFileBecomesPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no owner-only file mode")
	}
	text := "# mine\r\nexport MIRAGEGLASS_TOKEN=\"saved\" # why\r\n\r\nMIRAGEGLASS_PORT=9000"
	for name, item := range map[string]struct {
		mode, want os.FileMode
		environ    []string
		token      string
	}{
		"readable by everyone":       {0o644, 0o600, nil, "saved"},
		"readable by the group":      {0o640, 0o600, nil, "saved"},
		"token from the environment": {0o644, 0o600, []string{"MIRAGEGLASS_TOKEN=exported"}, "exported"},
		"already private":            {0o400, 0o400, nil, "saved"},
	} {
		dir := writeEnv(t, text)
		path := filepath.Join(dir, ".env")
		if err := os.Chmod(path, item.mode); err != nil {
			t.Fatal(err)
		}
		settings := load(t, dir, item.environ...)
		if mode := fileMode(t, path); mode != item.mode {
			t.Errorf("%s: loading the settings changed the mode to %o", name, mode)
		}
		if created, err := settings.EnsureToken(); created || err != nil || settings.UploadToken != item.token {
			t.Errorf("%s: created %v, token %q, %v", name, created, settings.UploadToken, err)
		}
		if mode := fileMode(t, path); mode != item.want {
			t.Errorf("%s: mode %o, want %o", name, mode, item.want)
		}
		if got := readEnv(t, dir); got != text {
			t.Errorf("%s: the content changed to %q", name, got)
		}
		if got := load(t, dir).UploadToken; got != "saved" {
			t.Errorf("%s: the saved token reads back as %q", name, got)
		}
	}
}

// ignoreNameCase applies the Windows rule for variable names on every system.
func ignoreNameCase(t *testing.T) {
	t.Helper()
	before := namesIgnoreCase
	namesIgnoreCase = true
	t.Cleanup(func() { namesIgnoreCase = before })
}

func TestWindowsNamesIgnoreCaseInEnvFile(t *testing.T) {
	ignoreNameCase(t)
	text := "# mine\nmirageglass_token=saved # why\nMirageglass_Port=9000\n"
	dir := writeEnv(t, text)
	settings := load(t, dir)
	if settings.UploadToken != "saved" || settings.TokenFromEnvironment || settings.Port != 9000 {
		t.Fatalf("token %q, port %d", settings.UploadToken, settings.Port)
	}
	if created, err := settings.EnsureToken(); created || err != nil || readEnv(t, dir) != text {
		t.Fatalf("the saved token was replaced: created %v, %v", created, err)
	}
	if got := load(t, dir, "Mirageglass_Token=exported").UploadToken; got != "exported" {
		t.Errorf("an exported token lost to .env: %q", got)
	}

	if err := settings.SaveToken("fresh"); err != nil {
		t.Fatal(err)
	}
	if err := settings.SavePort(8200); err != nil {
		t.Fatal(err)
	}
	if got := readEnv(t, dir); got != "# mine\nmirageglass_token=fresh # why\nMirageglass_Port=8200\n" {
		t.Errorf("saving did not edit the existing lines: %q", got)
	}
}

func TestWindowsSpellingsOfOneName(t *testing.T) {
	ignoreNameCase(t)
	for name, item := range map[string]struct{ text, value, edited string }{
		"the first spelling wins":        {"key=1\nKEY=2\n", "1", "key=new\nKEY=2\n"},
		"its last statement decides":     {"key=1\nKEY=2\nkey=3\n", "3", "key=1\nKEY=2\nkey=new\n"},
		"no value leaves it to the next": {"key\nKEY=2\n", "2", "key\nKEY=new\n"},
		"no value at all":                {"key\nKEY\n", "", "key='new'\nKEY\n"},
	} {
		if got := fileEnvironment(item.text, nil).get("Key"); got != item.value {
			t.Errorf("%s: %q, want %q", name, got, item.value)
		}
		edited := setEnvValue(item.text, "KEY", "new")
		if edited != item.edited {
			t.Errorf("%s: edited to %q, want %q", name, edited, item.edited)
		}
		if got := fileEnvironment(edited, nil).get("KEY"); got != "new" {
			t.Errorf("%s: the saved value reads back as %q", name, got)
		}
	}
	// python-dotenv compares the names inside ${...} exactly.
	values := fileEnvironment("a=${PATH}|${Path}\n", newEnvironment([]string{"Path=bin"}))
	if got := values.get("A"); got != "bin|" {
		t.Errorf("expanded to %q", got)
	}
}

func TestOtherSystemsKeepSpellingsApart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ignores the case of variable names")
	}
	if got := load(t, writeEnv(t, "mirageglass_token=other\n")).UploadToken; got != "" {
		t.Errorf("token %q", got)
	}
	if got := setEnvValue("key=1\n", "KEY", "new"); got != "key=1\nKEY=new\n" {
		t.Errorf("edited to %q", got)
	}
}

func TestTrustedProxies(t *testing.T) {
	saved := "FORWARDED_ALLOW_IPS=10.0.0.9\n"
	for name, item := range map[string]struct {
		text    string
		environ []string
		want    string
	}{
		"default":        {"", nil, "127.0.0.1,::1"},
		".env":           {saved, nil, "10.0.0.9"},
		"environment":    {saved, []string{"FORWARDED_ALLOW_IPS=10.1.0.0/16"}, "10.1.0.0/16"},
		"empty variable": {saved, []string{"FORWARDED_ALLOW_IPS="}, ""},
	} {
		if got := load(t, writeEnv(t, item.text), item.environ...).TrustedProxies; got != item.want {
			t.Errorf("%s: %q, want %q", name, got, item.want)
		}
	}
}

func TestLinkedEnvFileStaysALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating links needs extra rights on Windows")
	}
	target := filepath.Join(writeEnv(t, "A=1\n"), ".env")
	dir := t.TempDir()
	if err := os.Symlink(target, filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	if err := load(t, dir).SavePort(8200); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(filepath.Join(dir, ".env")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced")
	}
	if got := load(t, dir).Port; got != 8200 {
		t.Errorf("port %d", got)
	}
}
