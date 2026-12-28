// Package auth authorizes writes from automation clients and from the console.
//
// Automation uses the configured Bearer token. The console receives a
// short-lived, signed, host-only cookie that JavaScript cannot read. Console
// writes additionally need same-origin request metadata, which keeps a
// cross-site request from borrowing the cookie.
package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mirageglass/internal/config"
)

// ConsoleCookie is the name of the console session cookie.
const ConsoleCookie = "mirageglass_console"

const sessionPurpose = "mirageglass-console-session-v1"

var (
	// ErrUnauthorized means the request carries no accepted credential.
	ErrUnauthorized = errors.New("write authorization is required")
	// ErrNoToken means the server itself has no operation token.
	ErrNoToken = errors.New("MIRAGEGLASS_TOKEN is not configured")
)

// Method tells which credential authorized a write.
type Method string

const (
	OperationToken Method = "operation_token"
	ConsoleSession Method = "console_session"
)

// Authenticator checks credentials against the current settings.
type Authenticator struct {
	settings *config.Settings
	now      func() time.Time
	proxies  trustedProxies
}

// New uses time.Now when now is nil.
func New(settings *config.Settings, now func() time.Time) *Authenticator {
	if now == nil {
		now = time.Now
	}
	return &Authenticator{settings: settings, now: now, proxies: parseTrustedProxies(settings.TrustedProxies)}
}

// Scheme returns the scheme the client used. Only a trusted proxy may report
// it, as was the case under uvicorn.
func (a *Authenticator) Scheme(r *http.Request) string {
	if values := r.Header.Values("X-Forwarded-Proto"); len(values) > 0 && a.proxies.contain(r.RemoteAddr) {
		if scheme := strings.TrimSpace(values[len(values)-1]); scheme == "http" || scheme == "https" {
			return scheme
		}
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func (a *Authenticator) origin(r *http.Request) string {
	return strings.ToLower(a.Scheme(r) + "://" + r.Host)
}

type session struct {
	IssuedAt int64  `json:"iat"`
	Nonce    string `json:"nonce"`
	Origin   string `json:"origin"`
}

// sign derives a purpose-specific key, so the cookie never exposes anything
// computed directly from the operation token.
func (a *Authenticator) sign(encoded string) string {
	key := sha256.Sum256([]byte(sessionPurpose + "\x00" + a.settings.UploadToken))
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte(encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Authenticator) newSession(r *http.Request) (string, error) {
	nonce := make([]byte, 18)
	rand.Read(nonce)
	var payload bytes.Buffer
	encoder := json.NewEncoder(&payload)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(session{
		IssuedAt: a.now().Unix(),
		Nonce:    base64.RawURLEncoding.EncodeToString(nonce),
		Origin:   a.origin(r),
	}); err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(bytes.TrimSpace(payload.Bytes()))
	return encoded + "." + a.sign(encoded), nil
}

// readSession returns nil unless the cookie is authentic, current and issued
// for the origin of this request.
func (a *Authenticator) readSession(r *http.Request) *session {
	cookie, err := r.Cookie(ConsoleCookie)
	if err != nil || a.settings.UploadToken == "" {
		return nil
	}
	encoded, signature, ok := strings.Cut(cookie.Value, ".")
	if !ok || !sameSecret(signature, a.sign(encoded)) {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil
	}
	var decoded session
	if json.Unmarshal(payload, &decoded) != nil {
		return nil
	}
	age := a.now().Unix() - decoded.IssuedAt
	if age < 0 || age >= a.settings.ConsoleSessionTTLSeconds || decoded.Origin != a.origin(r) {
		return nil
	}
	return &decoded
}

// IssueConsoleSession sets or renews the session cookie. Call it before writing
// the response of a console page.
func (a *Authenticator) IssueConsoleSession(w http.ResponseWriter, r *http.Request) error {
	if !a.settings.ConsoleWriteEnabled || a.settings.UploadToken == "" {
		w.Header().Add("Set-Cookie", ConsoleCookie+`=""; expires=`+
			a.now().UTC().Format(http.TimeFormat)+"; Max-Age=0; Path=/; SameSite=lax")
		return nil
	}
	ttl := a.settings.ConsoleSessionTTLSeconds
	if current := a.readSession(r); current != nil && a.now().Unix()-current.IssuedAt < ttl/2 {
		return nil
	}
	value, err := a.newSession(r)
	if err != nil {
		return err
	}
	cookie := fmt.Sprintf("%s=%s; HttpOnly; Max-Age=%d; Path=/; SameSite=strict", ConsoleCookie, value, ttl)
	if a.Scheme(r) == "https" {
		cookie += "; Secure"
	}
	w.Header().Add("Set-Cookie", cookie)
	return nil
}

func (a *Authenticator) sameOrigin(r *http.Request) bool {
	expected := a.origin(r)
	if supplied := r.Header.Get("Origin"); supplied != "" {
		return strings.ToLower(strings.TrimRight(supplied, "/")) == expected
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		parsed, err := url.Parse(referer)
		return err == nil && parsed.User == nil &&
			strings.ToLower(parsed.Scheme+"://"+parsed.Host) == expected
	}
	// Browsers send Fetch Metadata even when they omit Origin.
	return strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "same-origin")
}

// sameSecret compares digests, so neither content nor length affects the time.
func sameSecret(supplied, expected string) bool {
	left, right := sha256.Sum256([]byte(supplied)), sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(left[:], right[:]) == 1
}

// HasOperationToken reports whether the request carries the Bearer token.
func (a *Authenticator) HasOperationToken(r *http.Request) bool {
	return a.settings.UploadToken != "" &&
		sameSecret(r.Header.Get("Authorization"), "Bearer "+a.settings.UploadToken)
}

// RequireOperationToken authorizes writes reserved for automation.
func (a *Authenticator) RequireOperationToken(r *http.Request) error {
	if a.settings.UploadToken == "" {
		return ErrNoToken
	}
	if !a.HasOperationToken(r) {
		return ErrUnauthorized
	}
	return nil
}

// RequireManagementWrite accepts the operation token or an enabled console
// session used from its own origin.
func (a *Authenticator) RequireManagementWrite(r *http.Request) (Method, error) {
	if a.HasOperationToken(r) {
		return OperationToken, nil
	}
	if !a.settings.ConsoleWriteEnabled || a.readSession(r) == nil || !a.sameOrigin(r) {
		return "", ErrUnauthorized
	}
	return ConsoleSession, nil
}
