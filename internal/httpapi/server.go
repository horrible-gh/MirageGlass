// Package httpapi serves the console, the API and the deck viewer.
//
// This file holds what every route shares: routing, cache policy, error and
// validation responses, JSON bodies, file responses, start-up and shutdown.
package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mirageglass/internal/auth"
	"mirageglass/internal/config"
	"mirageglass/internal/db"
	"mirageglass/internal/files"
	"mirageglass/internal/store"
	"mirageglass/internal/thumb"
)

// CaptureFunc takes a screenshot of an HTML file and reports whether it did.
type CaptureFunc func(htmlPath, pngPath string, settings *config.Settings) bool

// Options configures a server. Settings and Assets are required.
type Options struct {
	Settings *config.Settings
	Assets   fs.FS
	// Capture replaces thumb.Capture.
	Capture CaptureFunc
	// Now replaces time.Now for console sessions.
	Now func() time.Time
}

// Server is the HTTP handler and what the handlers share.
type Server struct {
	settings *config.Settings
	assets   fs.FS
	store    *store.Store
	auth     *auth.Authenticator
	capture  CaptureFunc
	routes   []*route
}

// New prepares the storage folder and the database, then registers all routes.
func New(options Options) (*Server, error) {
	settings := options.Settings
	if err := settings.EnsureDirs(); err != nil {
		return nil, err
	}
	database, err := db.Open(settings.DBPath, options.Assets)
	if err != nil {
		return nil, err
	}
	moved, err := files.MigrateLegacyLayout(settings)
	if err != nil {
		database.Close()
		return nil, err
	}
	if moved > 0 {
		log.Printf("Migrated %d legacy deck(s) to version 1.", moved)
	}

	s := &Server{
		settings: settings,
		assets:   options.Assets,
		store:    store.New(database),
		auth:     auth.New(settings, options.Now),
		capture:  options.Capture,
	}
	if s.capture == nil {
		s.capture = thumb.Capture
	}
	s.registerLibrary()
	s.registerDecks()
	s.registerHelp()
	s.registerViewer()
	s.Handle(http.MethodGet, "/healthz", s.healthz)
	s.Handle(http.MethodGet, "/", s.index)
	s.handle([]string{http.MethodGet, http.MethodHead}, "/static/{path:path}", s.static)
	return s, nil
}

// Settings returns the settings the server runs with.
func (s *Server) Settings() *config.Settings { return s.settings }

// Store returns the store the handlers use.
func (s *Server) Store() *store.Store { return s.store }

// Close releases the database. Call it after Serve has returned.
func (s *Server) Close() error { return s.store.DB().Close() }

// Serve answers requests until the context ends. It then stops accepting
// connections and waits for the requests in progress.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	server := &http.Server{Handler: s, ReadHeaderTimeout: 30 * time.Second}
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
	}
	return server.Shutdown(context.Background())
}

// --- routing ---------------------------------------------------------------

// HandlerFunc is an http.HandlerFunc that may return an error. The server turns
// the error into a response, so return one only before writing anything.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

type route struct {
	methods []string
	pattern *regexp.Regexp
	names   []string
	handler HandlerFunc
}

var parameterRE = regexp.MustCompile(`\{([a-z_]+)(:path)?\}`)

// Handle registers a route. "{name}" matches within one path segment and may
// have text around it, as in "/v{version_no}"; "{name:path}" also matches
// slashes and may be empty. Handlers read the values with r.PathValue. Among
// routes that match a request, the one registered first wins. A GET route does
// not answer HEAD.
func (s *Server) Handle(method, pattern string, handler HandlerFunc) {
	s.handle([]string{method}, pattern, handler)
}

func (s *Server) handle(methods []string, pattern string, handler HandlerFunc) {
	added := &route{methods: methods, handler: handler}
	var expression strings.Builder
	position := 0
	for _, match := range parameterRE.FindAllStringSubmatchIndex(pattern, -1) {
		expression.WriteString(regexp.QuoteMeta(pattern[position:match[0]]))
		if match[4] >= 0 {
			expression.WriteString(`(.*)`)
		} else {
			expression.WriteString(`([^/]+)`)
		}
		added.names = append(added.names, pattern[match[2]:match[3]])
		position = match[1]
	}
	expression.WriteString(regexp.QuoteMeta(pattern[position:]))
	added.pattern = regexp.MustCompile(`(?s)\A` + expression.String() + `\z`)
	s.routes = append(s.routes, added)
}

// find returns the route for a request, or the first route that knows the path
// but not the method.
func (s *Server) find(method, requestPath string) (found *route, values []string, allowed bool) {
	for _, candidate := range s.routes {
		match := candidate.pattern.FindStringSubmatch(requestPath)
		if match == nil {
			continue
		}
		if slices.Contains(candidate.methods, method) {
			return candidate, match[1:], true
		}
		if found == nil {
			found = candidate
		}
	}
	return found, nil, false
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) error {
	found, values, allowed := s.find(r.Method, r.URL.Path)
	switch {
	case allowed:
		for index, name := range found.names {
			r.SetPathValue(name, values[index])
		}
		return found.handler(w, r)
	case found != nil:
		w.Header().Set("Allow", strings.Join(found.methods, ", "))
		return fail(http.StatusMethodNotAllowed, "Method Not Allowed")
	}
	// A path that is only off by its trailing slash is redirected.
	if r.URL.Path != "/" {
		other := r.URL.Path + "/"
		if strings.HasSuffix(r.URL.Path, "/") {
			other = strings.TrimRight(r.URL.Path, "/")
		}
		if known, _, _ := s.find(r.Method, other); known != nil {
			target := s.auth.Scheme(r) + "://" + r.Host + other
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			writeRedirect(w, target)
			return nil
		}
	}
	return fail(http.StatusNotFound, "Not Found")
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	response := &policyWriter{ResponseWriter: w, request: r}
	defer func() {
		if reason := recover(); reason != nil {
			if reason == http.ErrAbortHandler {
				panic(reason)
			}
			log.Printf("%s %s failed: %v\n%s", r.Method, r.URL.Path, reason, debug.Stack())
			if response.started {
				// The status is already out; only a dropped connection can
				// tell the client that the body is incomplete.
				panic(http.ErrAbortHandler)
			}
			writeInternalError(response)
		}
	}()
	if err := s.route(response, r); err != nil {
		if response.started {
			log.Printf("%s %s failed after the response started: %v", r.Method, r.URL.Path, err)
			panic(http.ErrAbortHandler)
		}
		writeError(response, r, err)
	}
}

// --- cache policy ----------------------------------------------------------

// Version-specific viewer files never change once a version is ready.
var versionedViewerRE = regexp.MustCompile(`\A/v/[^/]+/v[1-9][0-9]*/`)

func cachePolicy(r *http.Request, status int) string {
	requestPath := r.URL.Path
	covered := requestPath == "/" || slices.ContainsFunc(
		[]string{"/static/", "/api/v1/", "/v/", "/thumbs/"},
		func(prefix string) bool { return strings.HasPrefix(requestPath, prefix) },
	)
	switch {
	case !covered:
		return ""
	case r.Method == http.MethodGet && status == http.StatusOK && versionedViewerRE.MatchString(requestPath):
		return "public, max-age=31536000, immutable"
	}
	return "no-store"
}

// policyWriter sets Cache-Control once the status is known.
type policyWriter struct {
	http.ResponseWriter
	request *http.Request
	started bool
}

func (w *policyWriter) WriteHeader(status int) {
	if !w.started && status >= 200 {
		w.started = true
		if policy := cachePolicy(w.request, status); policy != "" {
			w.Header().Set("Cache-Control", policy)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *policyWriter) Write(data []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

// ReadFrom keeps the zero-copy path of the underlying writer.
func (w *policyWriter) ReadFrom(source io.Reader) (int64, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return io.Copy(w.ResponseWriter, source)
}

func (w *policyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// --- responses -------------------------------------------------------------

func encodeJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buffer.Bytes(), "\n"), nil
}

func writeJSON(w http.ResponseWriter, status int, value any) error {
	data, err := encodeJSON(value)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	// A failed write means the client has gone.
	w.Write(data)
	return nil
}

// writeNoContent names a media type although there is no body, as the API always has.
func writeNoContent(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// writeRedirect sends a 307. The target may contain unescaped characters.
func writeRedirect(w http.ResponseWriter, target string) {
	const safe = ":/%#?=@[]!$&'()*+,;-._~"
	var location strings.Builder
	for index := 0; index < len(target); index++ {
		char := target[index]
		switch {
		case char >= '0' && char <= '9', char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z',
			strings.IndexByte(safe, char) >= 0:
			location.WriteByte(char)
		default:
			fmt.Fprintf(&location, "%%%02X", char)
		}
	}
	w.Header().Set("Location", location.String())
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusTemporaryRedirect)
}

// httpError is an error with a response status. Detail is a string or a value
// such as codedDetail.
type httpError struct {
	status int
	detail any
}

func (e *httpError) Error() string { return fmt.Sprintf("%d: %v", e.status, e.detail) }

type codedDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func fail(status int, detail string) error { return &httpError{status, detail} }

func failCode(status int, code, message string) error {
	return &httpError{status, codedDetail{code, message}}
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var known *httpError
	var invalid *validationError
	var missing *store.NotFoundError
	var conflict *store.ConflictError
	var status int
	var detail any
	switch {
	case errors.As(err, &known):
		status, detail = known.status, known.detail
	case errors.As(err, &invalid):
		status, detail = http.StatusUnprocessableEntity, invalid.issues
	case errors.As(err, &missing):
		status, detail = http.StatusNotFound, codedDetail{"not_found", missing.Error()}
	case errors.As(err, &conflict):
		status, detail = http.StatusConflict, codedDetail{conflict.Code, conflict.Message}
	case errors.Is(err, auth.ErrUnauthorized):
		status, detail = http.StatusUnauthorized,
			codedDetail{"unauthorized", "Write authorization is required."}
	case errors.Is(err, auth.ErrNoToken):
		status, detail = http.StatusInternalServerError, "MIRAGEGLASS_TOKEN is not configured."
	default:
		log.Printf("%s %s failed: %v", r.Method, r.URL.Path, err)
		writeInternalError(w)
		return
	}
	if err := writeJSON(w, status, map[string]any{"detail": detail}); err != nil {
		log.Printf("%s %s failed: %v", r.Method, r.URL.Path, err)
		writeInternalError(w)
	}
}

func writeInternalError(w http.ResponseWriter) {
	const message = "Internal Server Error"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(message)))
	w.WriteHeader(http.StatusInternalServerError)
	io.WriteString(w, message)
}

// --- validation ------------------------------------------------------------

// validationIssue is one entry of a 422 response.
type validationIssue struct {
	Type     string         `json:"type"`
	Location []any          `json:"loc"`
	Message  string         `json:"msg"`
	Input    any            `json:"input"`
	Context  map[string]any `json:"ctx,omitempty"`
}

type validationError struct{ issues []validationIssue }

func (e *validationError) Error() string { return fmt.Sprintf("invalid input: %v", e.issues) }

func invalid(issues ...validationIssue) error { return &validationError{issues} }

// pathInt reads an integer path parameter.
func pathInt(r *http.Request, name string) (int64, error) {
	return parseIntParameter("path", name, r.PathValue(name))
}

// queryInt reads an optional integer query parameter. It returns nil when the
// parameter is absent.
func queryInt(r *http.Request, name string) (*int64, error) {
	values := r.URL.Query()[name]
	if len(values) == 0 {
		return nil, nil
	}
	value, err := parseIntParameter("query", name, values[len(values)-1])
	if err != nil {
		return nil, err
	}
	return &value, nil
}

var zeroFractionRE = regexp.MustCompile(`\.0+\s*\z`)

func parseIntParameter(source, name, raw string) (int64, error) {
	value, ok := config.ParseInt(zeroFractionRE.ReplaceAllString(raw, ""))
	if !ok {
		return 0, invalid(validationIssue{
			Type:     "int_parsing",
			Location: []any{source, name},
			Message:  "Input should be a valid integer, unable to parse string as an integer",
			Input:    raw,
		})
	}
	return value, nil
}

// --- authorized writes and JSON bodies ---------------------------------------

// unauthorizedBodyLimit bounds how much JSON is read for a request that is
// going to be refused anyway.
const unauthorizedBodyLimit = 1 << 20

// Managed runs the handler only for an authorized write.
func (s *Server) Managed(handler HandlerFunc) HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if _, err := s.auth.RequireManagementWrite(r); err != nil {
			// A client still sending an upload would see a broken connection
			// instead of the 401, so take in what an accepted upload could be.
			io.CopyN(io.Discard, r.Body, max(0, s.settings.MaxZipBytes)+unauthorizedBodyLimit)
			return err
		}
		return handler(w, r)
	}
}

// ManagedJSON is Managed for handlers with a JSON body. Malformed JSON is
// reported before missing authorization, invalid fields after it.
func (s *Server) ManagedJSON(handler func(w http.ResponseWriter, r *http.Request, body *JSONBody) error) HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		_, unauthorized := s.auth.RequireManagementWrite(r)
		source := io.Reader(r.Body)
		if unauthorized != nil {
			source = io.LimitReader(r.Body, unauthorizedBodyLimit)
		}
		data, err := io.ReadAll(source)
		if err != nil {
			return fail(http.StatusBadRequest, "There was an error parsing the body")
		}
		if unauthorized != nil && len(data) == unauthorizedBodyLimit {
			return unauthorized
		}
		body, err := parseJSONBody(r.Header.Get("Content-Type"), data)
		if err != nil {
			return err
		}
		if unauthorized != nil {
			return unauthorized
		}
		return handler(w, r, body)
	}
}

// JSONBody validates the fields of a JSON object. Each getter returns a zero
// value for an invalid field and remembers the problem; call Err after reading
// all fields.
type JSONBody struct {
	raw    json.RawMessage
	fields map[string]json.RawMessage
	issues []validationIssue
}

func parseJSONBody(contentType string, data []byte) (*JSONBody, error) {
	notAnObject := func(input any) *JSONBody {
		return &JSONBody{issues: []validationIssue{{
			Type:     "model_attributes_type",
			Location: []any{"body"},
			Message:  "Input should be a valid dictionary or object to extract fields from",
			Input:    input,
		}}}
	}
	absent := &JSONBody{issues: []validationIssue{{
		Type: "missing", Location: []any{"body"}, Message: "Field required",
	}}}

	if len(data) == 0 {
		return absent, nil
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType != "application/json" &&
		!(strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json")) {
		return notAnObject(string(data)), nil
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil, fail(http.StatusBadRequest, "There was an error parsing the body")
	}
	var raw json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		position := int64(0)
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			position = max(0, syntax.Offset-1)
		}
		return nil, invalid(validationIssue{
			Type:     "json_invalid",
			Location: []any{"body", position},
			Message:  "JSON decode error",
			Input:    map[string]any{},
			Context:  map[string]any{"error": err.Error()},
		})
	}
	switch raw[0] {
	case 'n':
		return absent, nil
	case '{':
		body := &JSONBody{raw: raw}
		return body, json.Unmarshal(raw, &body.fields)
	}
	return notAnObject(raw), nil
}

// Err returns a 422 error when a field was invalid.
func (b *JSONBody) Err() error {
	if len(b.issues) > 0 {
		return invalid(b.issues...)
	}
	return nil
}

// Has reports whether the field is present, even as null.
func (b *JSONBody) Has(name string) bool {
	_, ok := b.fields[name]
	return ok
}

// Reject records a problem with a field. The type and message follow the
// existing API; context may be nil.
func (b *JSONBody) Reject(name, kind, message string, context map[string]any) {
	b.reject([]any{"body", name}, kind, message, b.fields[name], context)
}

func (b *JSONBody) reject(location []any, kind, message string, input any, context map[string]any) {
	b.issues = append(b.issues, validationIssue{kind, location, message, input, context})
}

// required returns nil after recording a missing field. Without an object there
// is nothing to look up, and that problem is already recorded.
func (b *JSONBody) required(name string) json.RawMessage {
	raw, ok := b.fields[name]
	if !ok && b.fields != nil {
		b.reject([]any{"body", name}, "missing", "Field required", b.raw, nil)
	}
	return raw
}

func (b *JSONBody) decodeString(location []any, raw json.RawMessage) (string, bool) {
	if raw[0] != '"' {
		b.reject(location, "string_type", "Input should be a valid string", raw, nil)
		return "", false
	}
	if hasLoneSurrogate(raw) {
		b.reject(location, "string_unicode",
			"Input should be a valid string, unable to parse raw data as a unicode string", raw, nil)
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		b.reject(location, "string_type", "Input should be a valid string", raw, nil)
		return "", false
	}
	return value, true
}

// hasLoneSurrogate finds \uD800-\uDFFF escapes without their other half, which
// encoding/json would silently replace.
func hasLoneSurrogate(raw []byte) bool {
	unit := func(at int) (uint64, bool) {
		if at+6 > len(raw) || raw[at] != '\\' || raw[at+1] != 'u' {
			return 0, false
		}
		value, err := strconv.ParseUint(string(raw[at+2:at+6]), 16, 16)
		return value, err == nil
	}
	for index := 0; index < len(raw); index++ {
		if raw[index] != '\\' {
			continue
		}
		first, ok := unit(index)
		if !ok {
			index++
			continue
		}
		index += 5
		if first < 0xd800 || first > 0xdfff {
			continue
		}
		second, ok := unit(index + 1)
		if first > 0xdbff || !ok || second < 0xdc00 || second > 0xdfff {
			return true
		}
		index += 6
	}
	return false
}

// String reads a required string of at most maxLength characters, or of any
// length when maxLength is 0.
func (b *JSONBody) String(name string, maxLength int) string {
	raw := b.required(name)
	if raw == nil {
		return ""
	}
	value, ok := b.decodeString([]any{"body", name}, raw)
	if ok && maxLength > 0 && utf8.RuneCountInString(value) > maxLength {
		b.Reject(name, "string_too_long",
			fmt.Sprintf("String should have at most %d characters", maxLength),
			map[string]any{"max_length": maxLength})
		return ""
	}
	return value
}

// OptionalString reads a string that may be null or absent; both return nil.
// Use Has to tell them apart.
func (b *JSONBody) OptionalString(name string, minLength int) *string {
	raw, ok := b.fields[name]
	if !ok || raw[0] == 'n' {
		return nil
	}
	value, ok := b.decodeString([]any{"body", name}, raw)
	if !ok {
		return nil
	}
	if utf8.RuneCountInString(value) < minLength {
		b.Reject(name, "string_too_short", "String should have at least "+count(minLength, "character"),
			map[string]any{"min_length": minLength})
		return nil
	}
	return &value
}

func count(number int, noun string) string {
	if number == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", number, noun)
}

// Int reads a required integer of at least minimum. Numbers beyond the range of
// int are clamped.
func (b *JSONBody) Int(name string, minimum int) int {
	raw := b.required(name)
	if raw == nil {
		return 0
	}
	if (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) || bytes.ContainsAny(raw, ".eE") {
		b.Reject(name, "int_type", "Input should be a valid integer", nil)
		return 0
	}
	// On overflow Atoi returns the nearest representable value.
	value, _ := strconv.Atoi(string(raw))
	if value < minimum {
		b.Reject(name, "greater_than_equal",
			fmt.Sprintf("Input should be greater than or equal to %d", minimum),
			map[string]any{"ge": minimum})
		return 0
	}
	return value
}

// AnyInt is the minimum for Int when every integer is valid.
const AnyInt = math.MinInt

// Bool reads a required boolean.
func (b *JSONBody) Bool(name string) bool {
	raw := b.required(name)
	if raw == nil {
		return false
	}
	if raw[0] != 't' && raw[0] != 'f' {
		b.Reject(name, "bool_type", "Input should be a valid boolean", nil)
		return false
	}
	return raw[0] == 't'
}

// StringList reads a required list of minItems to maxItems strings.
func (b *JSONBody) StringList(name string, minItems, maxItems int) []string {
	raw := b.required(name)
	if raw == nil {
		return nil
	}
	var items []json.RawMessage
	if raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
		b.Reject(name, "list_type", "Input should be a valid list", nil)
		return nil
	}
	if len(items) > maxItems {
		b.Reject(name, "too_long",
			fmt.Sprintf("List should have at most %s after validation, not %d", count(maxItems, "item"), len(items)),
			map[string]any{"field_type": "List", "max_length": maxItems, "actual_length": len(items)})
		return nil
	}
	values := make([]string, 0, len(items))
	for index, item := range items {
		if value, ok := b.decodeString([]any{"body", name, index}, item); ok {
			values = append(values, value)
		}
	}
	if len(values) < len(items) {
		return nil
	}
	if len(items) < minItems {
		b.Reject(name, "too_short",
			fmt.Sprintf("List should have at least %s after validation, not %d", count(minItems, "item"), len(items)),
			map[string]any{"field_type": "List", "min_length": minItems, "actual_length": len(items)})
		return nil
	}
	return values
}

// --- files -----------------------------------------------------------------

// mediaTypes is fixed here because the operating system's own table differs
// between machines, most visibly for .js on Windows.
var mediaTypes = map[string]string{
	".7z":          "application/x-7z-compressed",
	".aac":         "audio/aac",
	".apng":        "image/apng",
	".avif":        "image/avif",
	".bmp":         "image/bmp",
	".css":         "text/css",
	".csv":         "text/csv",
	".doc":         "application/msword",
	".docx":        "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".eot":         "application/vnd.ms-fontobject",
	".gif":         "image/gif",
	".glb":         "model/gltf-binary",
	".gltf":        "model/gltf+json",
	".heic":        "image/heic",
	".heif":        "image/heif",
	".htm":         "text/html",
	".html":        "text/html",
	".ico":         "image/vnd.microsoft.icon",
	".jpeg":        "image/jpeg",
	".jpg":         "image/jpeg",
	".js":          "text/javascript",
	".json":        "application/json",
	".m4a":         "audio/mp4",
	".m4v":         "video/x-m4v",
	".md":          "text/markdown",
	".mjs":         "text/javascript",
	".mov":         "video/quicktime",
	".mp3":         "audio/mpeg",
	".mp4":         "video/mp4",
	".mpeg":        "video/mpeg",
	".oga":         "audio/ogg",
	".ogg":         "audio/ogg",
	".ogv":         "video/ogg",
	".opus":        "audio/opus",
	".otf":         "font/otf",
	".pdf":         "application/pdf",
	".png":         "image/png",
	".ppt":         "application/vnd.ms-powerpoint",
	".pptx":        "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".rtf":         "application/rtf",
	".svg":         "image/svg+xml",
	".tif":         "image/tiff",
	".tiff":        "image/tiff",
	".ttf":         "font/ttf",
	".txt":         "text/plain",
	".vtt":         "text/vtt",
	".wasm":        "application/wasm",
	".wav":         "audio/wav",
	".weba":        "audio/webm",
	".webm":        "video/webm",
	".webmanifest": "application/manifest+json",
	".webp":        "image/webp",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".xhtml":       "application/xhtml+xml",
	".xls":         "application/vnd.ms-excel",
	".xlsx":        "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".xml":         "text/xml",
	".zip":         "application/zip",
}

// mediaType returns the Content-Type for a file name.
func mediaType(name string) string {
	kind, ok := mediaTypes[strings.ToLower(path.Ext(name))]
	if !ok {
		return "application/octet-stream"
	}
	if strings.HasPrefix(kind, "text/") {
		kind += "; charset=utf-8"
	}
	return kind
}

// serveFile sends a file from disk, with Range support. An empty contentType is
// chosen from the file name. Unlike http.ServeFile it does not redirect
// addresses that end in /index.html. It never answers 304: the caching policy
// does not rely on revalidation, and a 304 would replace an immutable policy.
func serveFile(w http.ResponseWriter, r *http.Request, filename, contentType string) error {
	file, err := os.Open(filename)
	if errors.Is(err, fs.ErrNotExist) {
		return fail(http.StatusNotFound, "not found")
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fail(http.StatusNotFound, "not found")
	}
	if contentType == "" {
		contentType = mediaType(info.Name())
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size()))
	http.ServeContent(w, unconditional(r), "", info.ModTime(), file)
	return nil
}

func unconditional(r *http.Request) *http.Request {
	copied := r.Clone(r.Context())
	for _, name := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
		copied.Header.Del(name)
	}
	return copied
}

// serveAsset sends an embedded file.
func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, name string) error {
	info, err := fs.Stat(s.assets, name)
	if err != nil || !info.Mode().IsRegular() {
		return fail(http.StatusNotFound, "Not Found")
	}
	data, err := fs.ReadFile(s.assets, name)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	w.Header().Set("Content-Type", mediaType(name))
	w.Header().Set("ETag", `"`+hex.EncodeToString(digest[:16])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	return nil
}

// --- common routes -----------------------------------------------------------

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) error {
	return writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) error {
	if err := s.auth.IssueConsoleSession(w, r); err != nil {
		return err
	}
	return s.serveAsset(w, unconditional(r), "web/index.html")
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) error {
	// fs.FS rejects "..", absolute and empty elements.
	name := r.PathValue("path")
	if !fs.ValidPath(name) {
		return fail(http.StatusNotFound, "Not Found")
	}
	return s.serveAsset(w, r, "web/"+name)
}
