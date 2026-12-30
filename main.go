// nurigeul (누리글) — NNTP Web Reader
// Copyright (C) 2026 nocromodro
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"golang.org/x/text/encoding/htmlindex"
	_ "modernc.org/sqlite"
)

const configPath = "config.json"

var (
	appVersion = "0.9.9.2"
	appRepoURL = "https://github.com/nocromodro/nurigeul.git"
)

func appUserAgent() string {
	return "nurigeul " + appVersion
}

type Config struct {
	NNTPServer   string `json:"nntp_server"`
	UseTLS       bool   `json:"use_tls"`
	UseStartTLS  bool   `json:"use_starttls,omitempty"`
	NNTPUser     string `json:"nntp_user"`
	NNTPPass     string `json:"nntp_pass"`
	DefaultName  string `json:"default_name,omitempty"`
	DefaultEmail string `json:"default_email,omitempty"`
	// DefaultFrom is the composed "Name <email>" form, kept in sync for
	// compatibility with older config files and versions.
	DefaultFrom     string   `json:"default_from"`
	Signature       string   `json:"signature"`
	DBPath          string   `json:"db_path"`
	ListenAddr      string   `json:"listen_addr"`
	SyncIntervalSec int      `json:"sync_interval_sec"`
	MaxArticles     int      `json:"max_articles"`
	KeepArticles    int      `json:"keep_articles"`
	OpenBrowser     bool     `json:"open_browser"`
	Killfile        []string `json:"killfile,omitempty"`
	LastGroup       string   `json:"last_group,omitempty"`
}

type GroupInfo struct {
	Name        string `json:"name"`
	UnreadCount int    `json:"unread_count"`
}

type Article struct {
	Number            int
	MessageID         string
	References        string
	UserAgent         string
	Subject           string
	Author            string
	Date              string
	Body              string
	Read              bool
	Depth             int
	KilledPlaceholder bool
	ReplyToMine       bool
}

type PageData struct {
	Groups          []GroupInfo
	CurrentGroup    string
	DefaultFrom     string
	SearchQuery     string
	Articles        []Article
	ArticlesLimit   int
	ArticlesHasMore bool
	NextArticles    int
	SelectedArticle *Article
	SelectedKilled  bool
	ComposeMode     bool
	ConfigMode      bool
	Config          Config
	KillfileText    string
	Version         string
	CSRFToken       string
	RepoURL         string
	ReplyTo         *Article
	QuotedBody      string
	LastSyncTime    string
	MobileView      string
	Error           string
	Success         string
}

var (
	cfgMu        sync.RWMutex
	cfgWriteMu   sync.Mutex // serialises every config.json write
	csrfOnce     sync.Once
	csrfToken    string
	cfg          Config
	db           *sql.DB
	nntpMu       sync.Mutex
	syncStateMu  sync.RWMutex
	lastSyncTime time.Time
	decoder      = &mime.WordDecoder{
		CharsetReader: charsetReader,
	}
	reHTMLTags = regexp.MustCompile(`<[^>]*>`)
	// insecureSkipVerifyForTests is only enabled by tests with a
	// self-signed fake server; it is never set in normal runs.
	insecureSkipVerifyForTests bool
)

func fatalExit(format string, args ...any) {
	log.Printf(format, args...)
	if runtime.GOOS == "windows" {
		fmt.Println("\nPremi INVIO per chiudere la finestra...")
		var dummy string
		fmt.Scanln(&dummy)
	}
	os.Exit(1)
}

func loadConfig(path string) Config {
	defaultCfg := Config{
		NNTPServer: "news.nurigeul.invalid:119",
		UseTLS:     false,
		NNTPUser:   "",
		NNTPPass:   "",
		// Name/email start empty so that an old config file with only
		// default_from migrates from it; normalizeIdentity fills them.
		DefaultFrom:     "Utente nurigeul <utente@example.com>",
		Signature:       "",
		DBPath:          "nurigeul.db",
		ListenAddr:      "127.0.0.1:8080",
		SyncIntervalSec: 120,
		MaxArticles:     60,
		KeepArticles:    0,
		OpenBrowser:     true,
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			normalizeIdentity(&defaultCfg)
			raw, _ := json.MarshalIndent(defaultCfg, "", "  ")
			if writeErr := os.WriteFile(path, raw, 0600); writeErr == nil {
				log.Printf("Creato file di configurazione predefinito: %s", path)
			}
			return defaultCfg
		}
		fatalExit("Errore lettura %s: %v", path, err)
	}

	if err := json.Unmarshal(data, &defaultCfg); err != nil {
		fatalExit("Errore sintassi JSON in %s: %v", path, err)
	}
	if defaultCfg.SyncIntervalSec < 15 {
		defaultCfg.SyncIntervalSec = 15
	}
	if defaultCfg.MaxArticles < 1 {
		defaultCfg.MaxArticles = 60
	}
	if defaultCfg.KeepArticles < 0 {
		defaultCfg.KeepArticles = 0
	}
	if strings.TrimSpace(defaultCfg.NNTPServer) == "" {
		defaultCfg.NNTPServer = "news.nurigeul.invalid:119"
	}
	if strings.TrimSpace(defaultCfg.DBPath) == "" {
		defaultCfg.DBPath = "nurigeul.db"
	}
	if strings.TrimSpace(defaultCfg.ListenAddr) == "" {
		defaultCfg.ListenAddr = "127.0.0.1:8080"
	}
	normalizeIdentity(&defaultCfg)
	return defaultCfg
}

// parseFromIdentity splits a From value such as "Nome <nome@example.com>"
// into display name and email address. Either part may be empty.
func parseFromIdentity(from string) (name, email string) {
	from = strings.TrimSpace(from)
	email = extractEmailAddr(from)
	if idx := strings.IndexByte(from, '<'); idx >= 0 {
		name = strings.Trim(strings.TrimSpace(from[:idx]), `"`)
		return name, email
	}
	if email != "" {
		return "", email
	}
	return from, ""
}

// composeFrom builds the From header value from separate name and email.
func composeFrom(name, email string) string {
	name = strings.TrimSpace(name)
	email = strings.TrimSpace(email)
	switch {
	case name != "" && email != "":
		return name + " <" + email + ">"
	case email != "":
		return email
	default:
		return name
	}
}

// identity returns the configured display name and email, deriving them
// from the legacy default_from field when the separate fields are empty.
func (c Config) identity() (name, email string) {
	name = strings.TrimSpace(c.DefaultName)
	email = strings.TrimSpace(c.DefaultEmail)
	if name == "" || email == "" {
		legacyName, legacyEmail := parseFromIdentity(c.DefaultFrom)
		if name == "" {
			name = legacyName
		}
		if email == "" {
			email = legacyEmail
		}
	}
	return name, email
}

// fromHeader returns the composed From value for composing and for
// recognising the user's own messages.
func (c Config) fromHeader() string {
	name, email := c.identity()
	if composed := composeFrom(name, email); composed != "" {
		return composed
	}
	return strings.TrimSpace(c.DefaultFrom)
}

// normalizeIdentity keeps default_name, default_email and the composed
// default_from in sync, migrating old config files on load.
func normalizeIdentity(c *Config) {
	name, email := c.identity()
	c.DefaultName = name
	c.DefaultEmail = email
	c.DefaultFrom = composeFrom(name, email)
}

func validateEmail(email string) error {
	if email == "" {
		return fmt.Errorf("email obbligatoria")
	}
	if strings.ContainsAny(email, " \t\r\n<>\"") || strings.Count(email, "@") != 1 {
		return fmt.Errorf("email non valida: %q", email)
	}
	local, domain, _ := strings.Cut(email, "@")
	if local == "" || domain == "" {
		return fmt.Errorf("email non valida: %q", email)
	}
	return nil
}

func getConfig() Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return cfg
}

func setConfig(c Config) {
	cfgMu.Lock()
	cfg = c
	cfgMu.Unlock()
}

func saveConfig(path string, c Config) error {
	if c.SyncIntervalSec < 15 {
		c.SyncIntervalSec = 15
	}
	if c.MaxArticles < 1 {
		c.MaxArticles = 60
	}
	if c.KeepArticles < 0 {
		c.KeepArticles = 0
	}
	if c.UseTLS {
		c.UseStartTLS = false
	}
	c.NNTPServer = normalizeNNTPAddr(c.NNTPServer, c.UseTLS)
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, ".nurigeul-cfg-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmpFile.Write(raw); err != nil {
		cleanup()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

const (
	maxOverviewBytes = 16 << 20 // cap for OVER/XOVER responses
	maxArticleBytes  = 8 << 20  // cap for ARTICLE responses
	maxPostBodyBytes = 1 << 20  // cap for an outgoing article body
)

// validateGroupName rejects anything that could break out of an NNTP
// command line (spaces, CR/LF, control characters) or that is not a
// plausible newsgroup name.
func validateGroupName(group string) error {
	if group == "" || len(group) > 255 {
		return fmt.Errorf("nome del gruppo non valido")
	}
	if strings.HasPrefix(group, ".") || strings.HasSuffix(group, ".") || strings.Contains(group, "..") {
		return fmt.Errorf("nome del gruppo non valido: %q", group)
	}
	for _, r := range group {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '-' || r == '_' || r == '+'
		if !ok {
			return fmt.Errorf("nome del gruppo non valido: %q", group)
		}
	}
	return nil
}

func validateNNTPUsername(user string) error {
	if user == "" {
		return nil
	}
	for _, r := range user {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("utente NNTP non valido: niente spazi o caratteri di controllo")
		}
	}
	return nil
}

func validateNNTPPassword(pass string) error {
	for _, r := range pass {
		if r == '\r' || r == '\n' || (r < ' ' && r != '\t') || r == 0x7f {
			return fmt.Errorf("password NNTP non valida: niente CR/LF o caratteri di controllo")
		}
	}
	return nil
}

func validateNoCRLF(what, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("%s non valido: niente CR/LF", what)
	}
	return nil
}

func validateListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("indirizzo di ascolto non valido %q: %v", addr, err)
	}
	_ = host
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("porta di ascolto non valida in %q", addr)
	}
	return nil
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// escapeLike escapes a user search string for use inside a LIKE pattern
// with ESCAPE '\', so % and _ are matched literally.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// sqliteDSN builds the SQLite DSN. Paths containing '?' or '#' go through
// a file: URI so they cannot inject extra DSN parameters.
func sqliteDSN(path string) string {
	pragmas := "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-8000)&_pragma=busy_timeout(5000)"
	if strings.ContainsAny(path, "?#") {
		u := url.URL{Scheme: "file", Path: path, RawQuery: pragmas}
		return u.String()
	}
	return path + "?" + pragmas
}

// readDotLinesLimited reads a dot-terminated multiline NNTP response,
// refusing anything larger than maxBytes so a hostile or broken server
// cannot exhaust memory. Dot-stuffing is removed by DotReader.
func readDotLinesLimited(conn *textproto.Conn, maxBytes int64) ([]string, error) {
	data, err := io.ReadAll(io.LimitReader(conn.DotReader(), maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("risposta NNTP troppo grande (oltre %d byte)", maxBytes)
	}
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil, nil
	}
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines, nil
}

// csrfTokenPath stores the CSRF token next to config.json so that open
// tabs keep working across restarts and upgrades: with a per-process
// token, every restart invalidated the forms in already-open pages.
const csrfTokenPath = ".nurigeul-csrf-token"

// loadOrCreateCSRFToken reads the token from path, generating and saving
// a new one (0600) when the file is missing or invalid. If the file
// cannot be written, an ephemeral token is returned so the UI still
// works for this run.
func loadOrCreateCSRFToken(path string) string {
	if data, err := os.ReadFile(path); err == nil {
		token := strings.TrimSpace(string(data))
		if raw, err := hex.DecodeString(token); err == nil && len(raw) == 32 {
			return token
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is effectively impossible; fall back to
		// a time-based value rather than running without a token.
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	token := hex.EncodeToString(b)
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		log.Printf("[CSRF] impossibile salvare il token in %s: %v (token valido solo per questa sessione)", path, err)
	} else {
		_ = os.Chmod(path, 0o600)
	}
	return token
}

// csrfTokenValue returns the CSRF token embedded in every form. It is
// loaded (or created) once at first use and then kept in memory.
func csrfTokenValue() string {
	csrfOnce.Do(func() {
		csrfToken = loadOrCreateCSRFToken(csrfTokenPath)
	})
	return csrfToken
}

// csrfRejectionReason returns "" when the request carries the valid
// token, otherwise a short reason for the log. The token alone is the
// proof that the form came from our own page: a foreign site cannot
// read it, so Origin and Sec-Fetch-Site are not checked on top. They
// caused false rejections when the page was opened in an embedded
// browser or webview (Origin: null, Sec-Fetch-Site: cross-site) even
// though the token was correct.
func csrfRejectionReason(r *http.Request) string {
	got := r.FormValue("csrf_token")
	if got == "" {
		return "token mancante"
	}
	want := csrfTokenValue()
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return "token non corrispondente"
	}
	return ""
}

func validCSRFRequest(r *http.Request) bool {
	return csrfRejectionReason(r) == ""
}

// csrfProtect rejects state-changing POSTs that do not carry the token
// from our own pages, so other websites cannot drive the local UI.
func csrfProtect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if reason := csrfRejectionReason(r); reason != "" {
				log.Printf("[CSRF] POST %s rifiutato: %s (Origin=%q Sec-Fetch-Site=%q Host=%q)",
					r.URL.Path, reason, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"), r.Host)
				writeCSRFError(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// writeCSRFError explains the rejection in plain words and offers a
// one-click reload of the page the form came from. This happens when a
// tab was opened before an upgrade or from a cached copy of the page.
func writeCSRFError(w http.ResponseWriter, r *http.Request) {
	target := "/"
	if ref := r.Header.Get("Referer"); ref != "" {
		if u, err := url.Parse(ref); err == nil && u.Host == r.Host && strings.HasPrefix(u.Path, "/") {
			target = u.Path
			if u.RawQuery != "" {
				target += "?" + u.RawQuery
			}
		}
	}
	// Cache-busting parameter: the reload must not be served from the
	// browser cache, or it would show the same stale form again.
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	target += sep + "_r=" + strconv.FormatInt(time.Now().UnixNano(), 10)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="it"><head><meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>nurigeul - richiesta rifiutata</title></head>
<body style="font-family:system-ui,sans-serif;margin:40px auto;max-width:560px;padding:0 16px;color:#1a1a1a;">
<h1 style="font-size:1.3em;">Richiesta rifiutata</h1>
<p>Il modulo che hai inviato non conteneva un token di sicurezza valido.
Succede di solito quando la scheda era aperta da prima di un aggiornamento
o di un riavvio di nurigeul, oppure quando il browser ha usato una copia
in cache della pagina.</p>
<p>Se stavi scrivendo un messaggio, il pulsante <strong>Indietro</strong>
del browser dovrebbe farti recuperare il testo.</p>
<p><a href="%s" style="display:inline-block;background:#ffcc00;color:#1a1a1a;font-weight:700;text-decoration:none;padding:10px 18px;border:1px solid #7a6200;border-radius:2px;">Ricarica la pagina e riprova</a></p>

</body></html>`, html.EscapeString(target))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func isMineAuthor(author, defaultFrom string) bool {
	a := strings.ToLower(strings.TrimSpace(author))
	d := strings.ToLower(strings.TrimSpace(defaultFrom))
	if a == "" || d == "" {
		return false
	}
	if a == d {
		return true
	}
	dEmail := extractEmailAddr(d)
	if dEmail != "" && strings.Contains(a, dEmail) {
		return true
	}
	return false
}

func openSystemBrowser(targetURL string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	if err := cmd.Start(); err != nil {
		log.Printf("Impossibile aprire automaticamente il browser (%v). Apri manualmente: %s", err, targetURL)
	}
}

func browserURLFromAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if strings.HasPrefix(addr, ":") {
			return "http://localhost" + addr
		}
		return "http://" + addr
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	return fmt.Sprintf("http://%s:%s", host, port)
}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return input, nil
	}
	return enc.NewDecoder().Reader(input), nil
}

func decodeHeader(s string) string {
	decoded, err := decoder.DecodeHeader(s)
	if err != nil {
		return s
	}
	return decoded
}

func generateMessageID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return fmt.Sprintf("<%d.%s@nurigeul.local>", time.Now().UnixNano(), hex.EncodeToString(b))
}

// stripSignature removes the signature from a message body: everything
// from the standard signature delimiter line ("-- " or "--", possibly
// already quoted with ">") onwards. Without a delimiter the text is
// returned unchanged.
func stripSignature(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		unquoted := trimmed
		for strings.HasPrefix(unquoted, ">") {
			unquoted = strings.TrimPrefix(strings.TrimPrefix(unquoted, ">"), " ")
		}
		if unquoted == "--" {
			return strings.TrimRight(strings.Join(lines[:i], "\n"), " \t\n")
		}
	}
	return strings.TrimSpace(text)
}

func quoteText(text string) string {
	body := stripSignature(text)
	if body == "" {
		return "\n"
	}
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		lines[i] = "> " + line
	}
	return strings.Join(lines, "\n") + "\n\n"
}

func extractEmailAddr(s string) string {
	if start := strings.IndexByte(s, '<'); start >= 0 {
		if end := strings.IndexByte(s[start+1:], '>'); end >= 0 {
			return strings.ToLower(strings.TrimSpace(s[start+1 : start+1+end]))
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.Contains(s, "@") && !strings.ContainsAny(s, " 	") {
		return s
	}
	return ""
}

func isKilledAuthor(author string, killfile []string) bool {
	if len(killfile) == 0 {
		return false
	}
	a := strings.ToLower(strings.TrimSpace(author))
	aEmail := extractEmailAddr(author)
	// Parte "nome visualizzato" prima di <email>, se presente
	aName := a
	if idx := strings.IndexByte(a, '<'); idx >= 0 {
		aName = strings.TrimSpace(a[:idx])
	}
	for _, entry := range killfile {
		e := strings.ToLower(strings.TrimSpace(entry))
		if e == "" {
			continue
		}
		if a == e {
			return true
		}
		if strings.Contains(e, "@") {
			if aEmail != "" && aEmail == e {
				return true
			}
			continue
		}
		if aName != "" && strings.Contains(aName, e) {
			return true
		}
	}
	return false
}

func parseKillfileText(raw string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(raw, "\n") {
		e := strings.TrimSpace(line)
		if e == "" {
			continue
		}
		key := strings.ToLower(e)
		if !seen[key] {
			seen[key] = true
			out = append(out, e)
		}
	}
	return out
}

func initDB() {
	var err error
	dsn := sqliteDSN(getConfig().DBPath)
	db, err = sql.Open("sqlite", dsn)
	if err != nil {
		fatalExit("Errore apertura SQLite: %v", err)
	}
	db.SetMaxOpenConns(1)

	schema := `
	CREATE TABLE IF NOT EXISTS subscriptions (
		group_name TEXT PRIMARY KEY
	);
	CREATE TABLE IF NOT EXISTS articles (
		group_name TEXT,
		number INTEGER,
		message_id TEXT,
		references_hdr TEXT,
		subject TEXT,
		author TEXT,
		date TEXT,
		body TEXT,
		read INTEGER DEFAULT 0,
		PRIMARY KEY (group_name, number)
	);
	CREATE INDEX IF NOT EXISTS idx_articles_group_read ON articles(group_name, read);
	CREATE INDEX IF NOT EXISTS idx_articles_msgid ON articles(message_id);`
	if _, err := db.Exec(schema); err != nil {
		fatalExit("Errore creazione schema SQLite: %v", err)
	}
	_, _ = db.Exec("ALTER TABLE articles ADD COLUMN user_agent TEXT DEFAULT ''")
	initFTS()
	_, _ = db.Exec("CREATE INDEX IF NOT EXISTS idx_articles_group_num ON articles(group_name, number DESC)")
	_, _ = db.Exec("CREATE INDEX IF NOT EXISTS idx_articles_group_read ON articles(group_name, read)")

	var count int
	db.QueryRow("SELECT COUNT(*) FROM subscriptions").Scan(&count)
	if count == 0 {
		db.Exec("INSERT INTO subscriptions (group_name) VALUES ('php.general'), ('php.internals')")
	}
}

// initFTS creates the FTS5 full-text index over subject, author and
// body, kept in sync by triggers. On an existing database the index is
// built once from the articles already stored.
func initFTS() {
	var exists int
	_ = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='articles_fts'`).Scan(&exists)
	stmts := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS articles_fts USING fts5(
			subject, author, body,
			content='articles', content_rowid='rowid',
			tokenize='unicode61 remove_diacritics 2')`,
		`CREATE TRIGGER IF NOT EXISTS articles_fts_ai AFTER INSERT ON articles BEGIN
			INSERT INTO articles_fts(rowid, subject, author, body)
			VALUES (new.rowid, new.subject, new.author, COALESCE(new.body, ''));
		END`,
		`CREATE TRIGGER IF NOT EXISTS articles_fts_ad AFTER DELETE ON articles BEGIN
			INSERT INTO articles_fts(articles_fts, rowid, subject, author, body)
			VALUES ('delete', old.rowid, old.subject, old.author, COALESCE(old.body, ''));
		END`,
		`CREATE TRIGGER IF NOT EXISTS articles_fts_au AFTER UPDATE ON articles BEGIN
			INSERT INTO articles_fts(articles_fts, rowid, subject, author, body)
			VALUES ('delete', old.rowid, old.subject, old.author, COALESCE(old.body, ''));
			INSERT INTO articles_fts(rowid, subject, author, body)
			VALUES (new.rowid, new.subject, new.author, COALESCE(new.body, ''));
		END`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			log.Printf("[DB] Indice full-text non disponibile (%v), la ricerca userà LIKE", err)
			return
		}
	}
	if exists == 0 {
		if _, err := db.Exec(`INSERT INTO articles_fts(articles_fts) VALUES('rebuild')`); err != nil {
			log.Printf("[DB] Costruzione indice full-text fallita: %v", err)
		}
	}
}

// ftsMatchQuery turns free text into a safe FTS5 MATCH expression: every
// word becomes a quoted prefix term, all words must match.
func ftsMatchQuery(q string) string {
	var terms []string
	for _, w := range strings.Fields(q) {
		w = strings.ReplaceAll(w, `"`, "")
		if w != "" {
			terms = append(terms, `"`+w+`"*`)
		}
	}
	return strings.Join(terms, " ")
}

func normalizeNNTPAddr(addr string, useTLS bool) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return addr
	}
	defaultPort := "119"
	if useTLS {
		defaultPort = "563"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		// Nessuna porta esplicita (o IPv6 senza parentesi)
		if strings.HasPrefix(addr, "[") {
			return addr + ":" + defaultPort
		}
		if strings.Count(addr, ":") == 0 {
			return net.JoinHostPort(addr, defaultPort)
		}
		return addr
	}
	if useTLS && port == "119" {
		return net.JoinHostPort(host, "563")
	}
	if !useTLS && port == "563" {
		return net.JoinHostPort(host, "119")
	}
	return net.JoinHostPort(host, port)
}

func dialNNTP() (*textproto.Conn, net.Conn, error) {
	snap := getConfig()
	if err := validateNNTPUsername(snap.NNTPUser); err != nil {
		return nil, nil, err
	}
	if err := validateNNTPPassword(snap.NNTPPass); err != nil {
		return nil, nil, err
	}
	if err := validateNoCRLF("server NNTP", snap.NNTPServer); err != nil {
		return nil, nil, err
	}
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var rawConn net.Conn
	var err error

	addr := normalizeNNTPAddr(snap.NNTPServer, snap.UseTLS)
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		host = addr
	}
	if snap.UseTLS {
		rawConn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecureSkipVerifyForTests}) // #nosec G402 -- only set by tests
	} else {
		rawConn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return nil, nil, err
	}

	rawConn.SetDeadline(time.Now().Add(30 * time.Second))
	conn := textproto.NewConn(rawConn)

	code, msg, err := conn.ReadCodeLine(-1)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("errore lettura banner NNTP: %v", err)
	}
	if code != 200 && code != 201 {
		conn.Close()
		return nil, nil, fmt.Errorf("connessione rifiutata dal server [%d]: %s", code, msg)
	}

	caps := readCapabilities(conn, rawConn)
	if snap.UseStartTLS && !snap.UseTLS {
		if len(caps) > 0 && !caps["STARTTLS"] {
			conn.Close()
			return nil, nil, fmt.Errorf("il server non annuncia STARTTLS nelle CAPABILITIES")
		}
		conn, rawConn, err = upgradeStartTLS(conn, rawConn, host)
		if err != nil {
			return nil, nil, err
		}
		// RFC 4642: capabilities must be re-read after the upgrade.
		_ = readCapabilities(conn, rawConn)
	}

	if snap.NNTPUser != "" {
		if err := authenticateNNTP(conn, snap.NNTPUser, snap.NNTPPass); err != nil {
			conn.Close()
			return nil, nil, err
		}
	}

	return conn, rawConn, nil
}

// readCapabilities asks the server for its CAPABILITIES list and returns
// the announced capability names. Servers that do not know the command
// simply yield an empty set; that is not an error.
func readCapabilities(conn *textproto.Conn, rawConn net.Conn) map[string]bool {
	caps := make(map[string]bool)
	bumpNNTPDeadline(rawConn)
	id, err := conn.Cmd("CAPABILITIES")
	if err != nil {
		return caps
	}
	conn.StartResponse(id)
	code, _, err := conn.ReadCodeLine(-1)
	if err != nil || code != 101 {
		conn.EndResponse(id)
		return caps
	}
	lines, err := readDotLinesLimited(conn, 64*1024)
	conn.EndResponse(id)
	if err != nil {
		return caps
	}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			caps[strings.ToUpper(fields[0])] = true
		}
	}
	return caps
}

// upgradeStartTLS issues STARTTLS and wraps the plain connection in TLS.
func upgradeStartTLS(conn *textproto.Conn, rawConn net.Conn, host string) (*textproto.Conn, net.Conn, error) {
	bumpNNTPDeadline(rawConn)
	id, err := conn.Cmd("STARTTLS")
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	conn.StartResponse(id)
	code, msg, err := conn.ReadCodeLine(-1)
	conn.EndResponse(id)
	if err != nil || code != 382 {
		conn.Close()
		return nil, nil, fmt.Errorf("STARTTLS rifiutato dal server [%d]: %s", code, msg)
	}
	tlsConn := tls.Client(rawConn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecureSkipVerifyForTests}) // #nosec G402 -- only set by tests
	bumpNNTPDeadline(rawConn)
	if err := tlsConn.Handshake(); err != nil {
		_ = rawConn.Close()
		return nil, nil, fmt.Errorf("handshake TLS dopo STARTTLS fallito: %v", err)
	}
	return textproto.NewConn(tlsConn), tlsConn, nil
}

// authenticateNNTP performs AUTHINFO USER/PASS. Some servers accept the
// username alone and answer 281 straight away; others ask for the
// password with 381.
func authenticateNNTP(conn *textproto.Conn, user, pass string) error {
	if err := validateNNTPUsername(user); err != nil {
		return err
	}
	if err := validateNNTPPassword(pass); err != nil {
		return err
	}
	id, err := conn.Cmd("AUTHINFO USER %s", user)
	if err != nil {
		return err
	}
	conn.StartResponse(id)
	code, msg, err := conn.ReadCodeLine(-1)
	conn.EndResponse(id)
	if err != nil {
		return fmt.Errorf("errore AUTHINFO USER [%d]: %s (%v)", code, msg, err)
	}
	if code == 281 {
		return nil
	}
	if code != 381 {
		return fmt.Errorf("errore AUTHINFO USER [%d]: %s", code, msg)
	}

	id, err = conn.Cmd("AUTHINFO PASS %s", pass)
	if err != nil {
		return err
	}
	conn.StartResponse(id)
	code, msg, err = conn.ReadCodeLine(-1)
	conn.EndResponse(id)
	if err != nil {
		return fmt.Errorf("errore AUTHINFO PASS [%d]: %s (%v)", code, msg, err)
	}
	if code != 281 {
		return fmt.Errorf("errore AUTHINFO PASS [%d]: %s", code, msg)
	}
	return nil
}

// fetchOverview tries OVER first and falls back to the older XOVER on
// servers that do not know OVER (500/501/502).
func fetchOverview(conn *textproto.Conn, rawConn net.Conn, first, last int) ([]string, error) {
	var lastErr error
	for _, verb := range []string{"OVER", "XOVER"} {
		id, err := conn.Cmd("%s %d-%d", verb, first, last)
		if err != nil {
			return nil, err
		}
		conn.StartResponse(id)
		code, msg, err := conn.ReadCodeLine(-1)
		if err == nil && code == 224 {
			bumpNNTPDeadline(rawConn)
			lines, readErr := readDotLinesLimited(conn, maxOverviewBytes)
			conn.EndResponse(id)
			return lines, readErr
		}
		conn.EndResponse(id)
		if err != nil {
			return nil, err
		}
		lastErr = fmt.Errorf("%s rifiutato dal server [%d]: %s", verb, code, msg)
		if code != 500 && code != 501 && code != 502 {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

func bumpNNTPDeadline(rawConn net.Conn) {
	if rawConn != nil {
		_ = rawConn.SetDeadline(time.Now().Add(30 * time.Second))
	}
}

func subscribeGroup(group string) error {
	group = strings.TrimSpace(group)
	if err := validateGroupName(group); err != nil {
		return err
	}

	nntpMu.Lock()
	conn, rawConn, err := dialNNTP()
	if err != nil {
		nntpMu.Unlock()
		return err
	}
	bumpNNTPDeadline(rawConn)

	id, err := conn.Cmd("GROUP %s", group)
	if err != nil {
		conn.Close()
		nntpMu.Unlock()
		return err
	}
	conn.StartResponse(id)
	_, _, err = conn.ReadResponse(211)
	conn.EndResponse(id)
	if err != nil {
		conn.Cmd("QUIT")
		conn.Close()
		nntpMu.Unlock()
		return fmt.Errorf("il gruppo '%s' non esiste sul server (%v)", group, err)
	}

	if _, err = db.Exec("INSERT OR IGNORE INTO subscriptions (group_name) VALUES (?)", group); err != nil {
		conn.Cmd("QUIT")
		conn.Close()
		nntpMu.Unlock()
		return err
	}

	// Reuse the same connection for the first sync instead of dialing again.
	err = syncGroupOnConn(conn, rawConn, group)
	conn.Cmd("QUIT")
	conn.Close()
	nntpMu.Unlock()
	return err
}

func syncGroup(group string) error {
	if err := validateGroupName(group); err != nil {
		return err
	}
	nntpMu.Lock()
	defer nntpMu.Unlock()

	conn, rawConn, err := dialNNTP()
	if err != nil {
		return err
	}
	defer conn.Close()
	err = syncGroupOnConn(conn, rawConn, group)
	conn.Cmd("QUIT")
	return err
}

// syncGroupOnConn syncs one group over an already open NNTP connection,
// so a full sync of every subscription needs a single connection and a
// single authentication. The caller owns the connection and the lock.
func syncGroupOnConn(conn *textproto.Conn, rawConn net.Conn, group string) error {
	if err := validateGroupName(group); err != nil {
		return err
	}
	bumpNNTPDeadline(rawConn)

	id, err := conn.Cmd("GROUP %s", group)
	if err != nil {
		return err
	}
	conn.StartResponse(id)
	_, info, err := conn.ReadResponse(211)
	conn.EndResponse(id)
	if err != nil {
		return err
	}

	parts := strings.Fields(info)
	if len(parts) < 3 {
		return fmt.Errorf("risposta GROUP malformata: %s", info)
	}
	serverLast, _ := strconv.Atoi(parts[2])

	var localLast int
	db.QueryRow("SELECT COALESCE(MAX(number), 0) FROM articles WHERE group_name = ?", group).Scan(&localLast)

	if localLast >= serverLast {
		return nil
	}

	maxArticles := getConfig().MaxArticles
	if maxArticles < 1 {
		maxArticles = 60
	}
	first := localLast + 1
	if localLast == 0 || serverLast-first >= maxArticles {
		first = serverLast - (maxArticles - 1)
	}
	if first < 1 {
		first = 1
	}

	lines, err := fetchOverview(conn, rawConn, first, serverLast)
	if err != nil {
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
		INSERT OR IGNORE INTO articles 
		(group_name, number, subject, author, date, message_id, references_hdr) 
		VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()

	for _, line := range lines {
		fields := strings.Split(line, "\t")
		if len(fields) >= 6 {
			num, _ := strconv.Atoi(fields[0])
			if _, err := stmt.Exec(group, num, decodeHeader(fields[1]), decodeHeader(fields[2]), fields[3], fields[4], fields[5]); err != nil {
				log.Printf("[Sync] Errore insert %s #%d: %v", group, num, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	pruneGroupArticles(group, getConfig().KeepArticles)
	return nil
}

func syncAllGroups() {
	groups := getSubscriptions()
	if len(groups) > 0 {
		nntpMu.Lock()
		conn, rawConn, err := dialNNTP()
		if err != nil {
			log.Printf("[Background Sync] Connessione NNTP fallita: %v", err)
		} else {
			for _, g := range groups {
				if err := syncGroupOnConn(conn, rawConn, g.Name); err != nil {
					log.Printf("[Background Sync] Errore su %s: %v", g.Name, err)
				}
			}
			conn.Cmd("QUIT")
			conn.Close()
		}
		nntpMu.Unlock()
	}
	syncStateMu.Lock()
	lastSyncTime = time.Now()
	syncStateMu.Unlock()
}

func pruneGroupArticles(group string, keep int) {
	if keep <= 0 || group == "" {
		return
	}
	_, err := db.Exec(`
		DELETE FROM articles
		WHERE group_name = ?
		  AND number NOT IN (
		      SELECT number FROM articles
		      WHERE group_name = ?
		      ORDER BY number DESC
		      LIMIT ?
		  )`, group, group, keep)
	if err != nil {
		log.Printf("[DB] Errore pruning %s: %v", group, err)
	}
}

func startBackgroundSync(ctx context.Context) {
	syncAllGroups()

	currentSec := getConfig().SyncIntervalSec
	if currentSec < 15 {
		currentSec = 15
	}
	ticker := time.NewTicker(time.Duration(currentSec) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("[Background Sync] Arresto worker completato.")
			return
		case <-ticker.C:
			log.Println("[Background Sync] Controllo nuovi messaggi...")
			syncAllGroups()
			newSec := getConfig().SyncIntervalSec
			if newSec < 15 {
				newSec = 15
			}
			if newSec != currentSec {
				currentSec = newSec
				ticker.Reset(time.Duration(currentSec) * time.Second)
			}
		}
	}
}

func getSubscriptions() []GroupInfo {
	killfile := append([]string(nil), getConfig().Killfile...)

	rows, err := db.Query(`SELECT group_name FROM subscriptions ORDER BY group_name ASC`)
	if err != nil {
		return nil
	}
	var groups []GroupInfo
	indexByName := make(map[string]int)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			continue
		}
		indexByName[name] = len(groups)
		groups = append(groups, GroupInfo{Name: name})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.Printf("[DB] Errore iterazione sottoscrizioni: %v", err)
	}

	// Unread counts are aggregated by SQL per distinct author, so the
	// killfile check runs once per author instead of once per article
	// and no article rows are loaded just to count them.
	counts, err := db.Query(`
		SELECT group_name, COALESCE(author, ''), COUNT(*)
		FROM articles
		WHERE read = 0
		GROUP BY group_name, author`)
	if err != nil {
		return groups
	}
	defer counts.Close()
	for counts.Next() {
		var name, author string
		var n int
		if err := counts.Scan(&name, &author, &n); err != nil {
			continue
		}
		idx, ok := indexByName[name]
		if ok && !isKilledAuthor(author, killfile) {
			groups[idx].UnreadCount += n
		}
	}
	if err := counts.Err(); err != nil {
		log.Printf("[DB] Errore conteggio non letti: %v", err)
	}
	return groups
}

// articlePageSize is how many articles the thread list loads at once;
// older ones are one click away instead of being loaded every time.
const articlePageSize = 300

// loadArticlePage returns the newest limit articles of a group (or the
// newest limit search matches) in ascending number order, plus whether
// older matching articles exist beyond the page.
func loadArticlePage(group, searchQuery string, limit int) ([]Article, bool) {
	if limit < 1 {
		limit = articlePageSize
	}
	var rows *sql.Rows
	var err error
	if searchQuery != "" {
		if match := ftsMatchQuery(searchQuery); match != "" {
			rows, err = db.Query(`
				SELECT a.number, COALESCE(a.message_id,''), COALESCE(a.references_hdr,''), a.subject, a.author, a.date, a.read
				FROM articles_fts
				JOIN articles a ON a.rowid = articles_fts.rowid
				WHERE a.group_name = ? AND articles_fts MATCH ?
				ORDER BY a.number DESC LIMIT ?`,
				group, match, limit+1)
			if err != nil {
				log.Printf("[DB] Ricerca full-text fallita (%v), ripiego su LIKE", err)
				rows = nil
			}
		}
	}
	if rows == nil && searchQuery != "" {
		like := "%" + escapeLike(searchQuery) + "%"
		if len([]rune(searchQuery)) >= 3 {
			rows, err = db.Query(`
				SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
				FROM articles
				WHERE group_name = ? AND (subject LIKE ? ESCAPE '\' OR author LIKE ? ESCAPE '\' OR COALESCE(body,'') LIKE ? ESCAPE '\')
				ORDER BY number DESC LIMIT ?`,
				group, like, like, like, limit+1)
		} else {
			rows, err = db.Query(`
				SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
				FROM articles
				WHERE group_name = ? AND (subject LIKE ? ESCAPE '\' OR author LIKE ? ESCAPE '\')
				ORDER BY number DESC LIMIT ?`,
				group, like, like, limit+1)
		}
	} else if rows == nil {
		rows, err = db.Query(`
			SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
			FROM articles WHERE group_name = ?
			ORDER BY number DESC LIMIT ?`, group, limit+1)
	}
	if err != nil {
		log.Printf("[DB] Errore caricamento articoli %s: %v", group, err)
		return nil, false
	}
	defer rows.Close()
	var flat []Article
	for rows.Next() {
		var a Article
		if err := rows.Scan(&a.Number, &a.MessageID, &a.References, &a.Subject, &a.Author, &a.Date, &a.Read); err == nil {
			flat = append(flat, a)
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("[DB] Errore iterazione articoli %s: %v", group, err)
	}
	hasMore := len(flat) > limit
	if hasMore {
		flat = flat[:limit]
	}
	// Back to ascending order for threading and display.
	for i, j := 0, len(flat)-1; i < j; i, j = i+1, j-1 {
		flat[i], flat[j] = flat[j], flat[i]
	}
	return flat, hasMore
}

func buildThreadedList(flat []Article) []Article {
	type node struct {
		article   Article
		children  []*node
		hasParent bool
	}

	nodesByID := make(map[string]*node, len(flat))
	allNodes := make([]*node, 0, len(flat))

	for _, a := range flat {
		n := &node{article: a}
		allNodes = append(allNodes, n)
		if a.MessageID != "" {
			nodesByID[strings.TrimSpace(a.MessageID)] = n
		}
	}

	isAncestor := func(candidateAncestor, target *node) bool {
		visited := make(map[*node]bool)
		var check func(curr *node) bool
		check = func(curr *node) bool {
			if curr == target {
				return true
			}
			if visited[curr] {
				return false
			}
			visited[curr] = true
			for _, ch := range curr.children {
				if check(ch) {
					return true
				}
			}
			return false
		}
		return check(candidateAncestor)
	}

	for _, n := range allNodes {
		refs := strings.Fields(n.article.References)
		for i := len(refs) - 1; i >= 0; i-- {
			refID := strings.TrimSpace(refs[i])
			if parent, ok := nodesByID[refID]; ok && parent != n && !isAncestor(n, parent) {
				parent.children = append(parent.children, n)
				n.hasParent = true
				break
			}
		}
	}

	var roots []*node
	for _, n := range allNodes {
		if !n.hasParent {
			roots = append(roots, n)
		}
	}
	sort.Slice(roots, func(i, j int) bool {
		return roots[i].article.Number > roots[j].article.Number
	})

	var result []Article
	visitedWalk := make(map[*node]bool)
	var walk func(n *node, depth int)
	walk = func(n *node, depth int) {
		if visitedWalk[n] {
			return
		}
		visitedWalk[n] = true

		if depth > 6 {
			depth = 6
		}
		n.article.Depth = depth
		result = append(result, n.article)

		sort.Slice(n.children, func(i, j int) bool {
			return n.children[i].article.Number < n.children[j].article.Number
		})
		for _, child := range n.children {
			walk(child, depth+1)
		}
	}

	for _, r := range roots {
		walk(r, 0)
	}

	return result
}

func normalizeMsgID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.Trim(id, "<>")
	return strings.ToLower(id)
}

func markRepliesToMine(articles []Article, defaultFrom string) []Article {
	if strings.TrimSpace(defaultFrom) == "" || len(articles) == 0 {
		return articles
	}
	byMsgID := make(map[string]Article, len(articles))
	for _, a := range articles {
		if key := normalizeMsgID(a.MessageID); key != "" {
			byMsgID[key] = a
		}
	}
	out := make([]Article, len(articles))
	copy(out, articles)
	for i := range out {
		if out[i].KilledPlaceholder || isMineAuthor(out[i].Author, defaultFrom) {
			continue
		}
		refs := strings.Fields(out[i].References)
		if len(refs) == 0 {
			continue
		}
		for j := len(refs) - 1; j >= 0; j-- {
			refID := normalizeMsgID(refs[j])
			if refID == "" {
				continue
			}
			if parent, ok := byMsgID[refID]; ok {
				if isMineAuthor(parent.Author, defaultFrom) {
					out[i].ReplyToMine = true
				}
				break
			}
		}
	}
	return out
}

func buildThreadedListWithKillfile(flat []Article, killfile []string) []Article {
	threaded := buildThreadedList(flat)
	if len(killfile) == 0 {
		return threaded
	}
	killed := make([]bool, len(threaded))
	for i, a := range threaded {
		if isKilledAuthor(a.Author, killfile) {
			killed[i] = true
		}
	}
	// Un articolo killato diventa segnaposto collassato solo se ha almeno un discendente visibile
	keepAsPlaceholder := make([]bool, len(threaded))
	for i, a := range threaded {
		if !killed[i] {
			continue
		}
		for j := i + 1; j < len(threaded); j++ {
			if threaded[j].Depth <= a.Depth {
				break
			}
			if !killed[j] {
				keepAsPlaceholder[i] = true
				break
			}
		}
	}
	var out []Article
	for i, a := range threaded {
		if killed[i] {
			if keepAsPlaceholder[i] {
				a.KilledPlaceholder = true
				a.Subject = "[messaggio nascosto]"
				a.Author = ""
				out = append(out, a)
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

func decodeBodyPart(r io.Reader, contentType, transferEncoding string) string {
	switch strings.ToLower(strings.TrimSpace(transferEncoding)) {
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err == nil {
		if cs, ok := params["charset"]; ok {
			r, _ = charsetReader(cs, r)
		}
	}

	buf := new(bytes.Buffer)
	const maxBodyBytes = 2 * 1024 * 1024
	io.Copy(buf, io.LimitReader(r, maxBodyBytes))
	text := buf.String()

	if strings.EqualFold(mediaType, "text/html") {
		text = reHTMLTags.ReplaceAllString(text, "")
		text = html.UnescapeString(text)
	}
	return text
}

func extractUserAgentHeader(h mail.Header, rawMsg string) string {
	for _, key := range []string{"User-Agent", "X-Newsreader", "X-Mailer"} {
		if v := strings.TrimSpace(h.Get(key)); v != "" {
			return decodeHeader(v)
		}
	}
	// Fallback su righe grezze dell'header (es. folding o varianti non standard)
	for _, line := range strings.Split(rawMsg, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			break
		}
		lower := strings.ToLower(line)
		for _, prefix := range []string{"user-agent:", "x-newsreader:", "x-mailer:"} {
			if strings.HasPrefix(lower, prefix) {
				val := strings.TrimSpace(line[len(prefix):])
				if val != "" {
					return decodeHeader(val)
				}
			}
		}
	}
	return ""
}

func extractReadableBody(msg *mail.Message) string {
	ct := msg.Header.Get("Content-Type")
	cte := msg.Header.Get("Content-Transfer-Encoding")

	if ct == "" {
		return decodeBodyPart(msg.Body, "text/plain; charset=utf-8", cte)
	}

	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil || !strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		return decodeBodyPart(msg.Body, ct, cte)
	}

	boundary, ok := params["boundary"]
	if !ok {
		return decodeBodyPart(msg.Body, "text/plain", cte)
	}

	mr := multipart.NewReader(msg.Body, boundary)
	var plainText, htmlFallback string

	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		partCT := part.Header.Get("Content-Type")
		partCTE := part.Header.Get("Content-Transfer-Encoding")
		partMedia, partParams, _ := mime.ParseMediaType(partCT)

		if strings.HasPrefix(strings.ToLower(partMedia), "multipart/") {
			if subBoundary, hasSub := partParams["boundary"]; hasSub {
				subReader := multipart.NewReader(part, subBoundary)
				for {
					subPart, subErr := subReader.NextPart()
					if subErr != nil {
						break
					}
					subCT := subPart.Header.Get("Content-Type")
					subCTE := subPart.Header.Get("Content-Transfer-Encoding")
					subMedia, _, _ := mime.ParseMediaType(subCT)
					if (strings.EqualFold(subMedia, "text/plain") || subMedia == "") && plainText == "" {
						plainText = decodeBodyPart(subPart, subCT, subCTE)
					} else if strings.EqualFold(subMedia, "text/html") && htmlFallback == "" {
						htmlFallback = decodeBodyPart(subPart, subCT, subCTE)
					}
				}
			}
			continue
		}

		if (strings.EqualFold(partMedia, "text/plain") || partMedia == "") && plainText == "" {
			plainText = decodeBodyPart(part, partCT, partCTE)
		} else if strings.EqualFold(partMedia, "text/html") && htmlFallback == "" {
			htmlFallback = decodeBodyPart(part, partCT, partCTE)
		}
	}

	if plainText != "" {
		return plainText
	}
	if htmlFallback != "" {
		return htmlFallback
	}
	return "(Nessun contenuto testuale leggibile nell'articolo)"
}

func getArticle(group string, number int) (*Article, error) {
	if err := validateGroupName(group); err != nil {
		return nil, err
	}
	var art Article
	var cachedBody sql.NullString
	err := db.QueryRow(`
		SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), COALESCE(user_agent,''), subject, author, date, body, read 
		FROM articles WHERE group_name = ? AND number = ?`, group, number).
		Scan(&art.Number, &art.MessageID, &art.References, &art.UserAgent, &art.Subject, &art.Author, &art.Date, &cachedBody, &art.Read)
	if err != nil {
		return nil, err
	}

	if cachedBody.Valid && cachedBody.String != "" {
		db.Exec("UPDATE articles SET read = 1 WHERE group_name = ? AND number = ?", group, number)
		art.Body = cachedBody.String
		art.Read = true
		return &art, nil
	}

	nntpMu.Lock()
	defer nntpMu.Unlock()

	conn, rawConn, err := dialNNTP()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	bumpNNTPDeadline(rawConn)

	id, err := conn.Cmd("GROUP %s", group)
	if err != nil {
		return nil, err
	}
	conn.StartResponse(id)
	_, _, err = conn.ReadResponse(211)
	conn.EndResponse(id)
	if err != nil {
		return nil, err
	}

	id, err = conn.Cmd("ARTICLE %d", number)
	if err != nil {
		return nil, err
	}
	conn.StartResponse(id)
	if _, _, err := conn.ReadResponse(220); err != nil {
		conn.EndResponse(id)
		return nil, err
	}
	bumpNNTPDeadline(rawConn)
	lines, err := readDotLinesLimited(conn, maxArticleBytes)
	conn.EndResponse(id)
	conn.Cmd("QUIT")
	if err != nil {
		return nil, err
	}

	rawMsg := strings.Join(lines, "\r\n")
	msg, err := mail.ReadMessage(strings.NewReader(rawMsg))
	if err != nil {
		art.Body = rawMsg
		return &art, nil
	}

	ua := extractUserAgentHeader(msg.Header, rawMsg)
	art.UserAgent = ua
	art.Body = extractReadableBody(msg)
	art.Read = true

	db.Exec("UPDATE articles SET body = ?, user_agent = ?, read = 1 WHERE group_name = ? AND number = ?", art.Body, art.UserAgent, group, number)
	return &art, nil
}

func sanitizeHeaderValue(v string) string {
	v = strings.ReplaceAll(v, "\r", " ")
	v = strings.ReplaceAll(v, "\n", " ")
	return strings.TrimSpace(v)
}

func formatFromHeader(from string) string {
	from = strings.TrimSpace(from)
	lt := strings.LastIndex(from, "<")
	gt := strings.LastIndex(from, ">")
	if lt > 0 && gt > lt {
		name := strings.TrimSpace(from[:lt])
		name = strings.Trim(name, `"`)
		addr := strings.TrimSpace(from[lt : gt+1])
		if name != "" && hasNonASCII(name) {
			return mime.QEncoding.Encode("utf-8", name) + " " + addr
		}
	}
	if hasNonASCII(from) {
		return mime.QEncoding.Encode("utf-8", from)
	}
	return from
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return true
		}
	}
	return false
}

func postArticle(group, from, subject, references, body string) error {
	group = strings.TrimSpace(group)
	if err := validateGroupName(group); err != nil {
		return err
	}
	if len(body) > maxPostBodyBytes {
		return fmt.Errorf("messaggio troppo lungo (massimo %d byte)", maxPostBodyBytes)
	}
	from = sanitizeHeaderValue(from)
	subject = sanitizeHeaderValue(subject)
	references = sanitizeHeaderValue(references)

	if group == "" || from == "" || subject == "" || strings.TrimSpace(body) == "" {
		return fmt.Errorf("tutti i campi (Mittente, Oggetto, Messaggio) sono obbligatori")
	}

	nntpMu.Lock()
	defer nntpMu.Unlock()

	conn, rawConn, err := dialNNTP()
	if err != nil {
		return err
	}
	defer conn.Close()
	bumpNNTPDeadline(rawConn)

	id, err := conn.Cmd("POST")
	if err != nil {
		return err
	}
	conn.StartResponse(id)
	_, _, err = conn.ReadResponse(340)
	conn.EndResponse(id)
	if err != nil {
		return fmt.Errorf("il server rifiuta il posting (340 non ricevuto): %v", err)
	}

	dw := conn.DotWriter()
	safeFrom := formatFromHeader(sanitizeHeaderValue(from))
	safeGroup := sanitizeHeaderValue(group)
	safeRefs := sanitizeHeaderValue(references)
	encodedSubject := mime.QEncoding.Encode("utf-8", sanitizeHeaderValue(subject))

	fmt.Fprintf(dw, "From: %s\r\n", safeFrom)
	fmt.Fprintf(dw, "Newsgroups: %s\r\n", safeGroup)
	fmt.Fprintf(dw, "Subject: %s\r\n", encodedSubject)
	fmt.Fprintf(dw, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(dw, "Message-ID: %s\r\n", generateMessageID())
	fmt.Fprintf(dw, "User-Agent: %s\r\n", appUserAgent())
	fmt.Fprintf(dw, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(dw, "Content-Type: text/plain; charset=UTF-8\r\n")
	fmt.Fprintf(dw, "Content-Transfer-Encoding: 8bit\r\n")
	if safeRefs != "" {
		fmt.Fprintf(dw, "References: %s\r\n", safeRefs)
	}
	fmt.Fprintf(dw, "\r\n")

	normalizedBody := strings.ReplaceAll(body, "\r\n", "\n")
	normalizedBody = strings.ReplaceAll(normalizedBody, "\n", "\r\n")
	fmt.Fprint(dw, normalizedBody)

	if sig := strings.TrimSpace(getConfig().Signature); sig != "" {
		sig = strings.ReplaceAll(sig, "\r\n", "\n")
		sig = strings.ReplaceAll(sig, "\n", "\r\n")
		fmt.Fprintf(dw, "\r\n-- \r\n%s\r\n", sig)
	}

	if err := dw.Close(); err != nil {
		return err
	}
	bumpNNTPDeadline(rawConn)

	_, _, err = conn.ReadResponse(240)
	conn.Cmd("QUIT")
	if err != nil {
		return fmt.Errorf("articolo rifiutato dal server: %v", err)
	}

	return nil
}

// shortGroupName abbreviates a newsgroup name for narrow screens by
// reducing every component except the last to its first letter:
// "comp.lang.go" -> "c.l.go", "it.discussioni.auto" -> "i.d.auto".
// Names with at most two components are returned unchanged.
func shortGroupName(name string) string {
	parts := strings.Split(name, ".")
	if len(parts) <= 2 {
		return name
	}
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] != "" {
			parts[i] = parts[i][:1]
		}
	}
	return strings.Join(parts, ".")
}

var reURL = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"']+`)

// renderBodyHTML escapes a message body for display and turns URLs into
// clickable links. Only http://, https:// and www. addresses are
// linkified; everything else stays plain escaped text, so a hostile
// article cannot inject markup.
func renderBodyHTML(text string) template.HTML {
	var b strings.Builder
	last := 0
	for _, loc := range reURL.FindAllStringIndex(text, -1) {
		raw := text[loc[0]:loc[1]]
		// Trailing punctuation usually belongs to the sentence, not
		// the URL: "vedi https://example.com." or "(https://x.it)".
		trimmed := strings.TrimRight(raw, ".,;:!?")
		for len(trimmed) > 0 {
			lastChar := trimmed[len(trimmed)-1]
			if (lastChar == ')' && strings.Count(trimmed, "(") < strings.Count(trimmed, ")")) ||
				(lastChar == ']' && strings.Count(trimmed, "[") < strings.Count(trimmed, "]")) ||
				(lastChar == '}' && strings.Count(trimmed, "{") < strings.Count(trimmed, "}")) {
				trimmed = trimmed[:len(trimmed)-1]
				continue
			}
			break
		}
		if trimmed == "" || strings.EqualFold(trimmed, "www.") {
			continue
		}
		href := trimmed
		if strings.HasPrefix(strings.ToLower(trimmed), "www.") {
			href = "https://" + trimmed
		}
		b.WriteString(html.EscapeString(text[last:loc[0]]))
		b.WriteString(`<a href="`)
		b.WriteString(html.EscapeString(href))
		b.WriteString(`" target="_blank" rel="noopener noreferrer">`)
		b.WriteString(html.EscapeString(trimmed))
		b.WriteString(`</a>`)
		last = loc[0] + len(trimmed)
	}
	b.WriteString(html.EscapeString(text[last:]))
	return template.HTML(b.String())
}

var templateFuncs = template.FuncMap{
	"add":        func(a, b int) int { return a + b },
	"hasPrefix":  strings.HasPrefix,
	"indent":     func(depth int) int { return 15 + (depth * 18) },
	"isMine":     isMineAuthor,
	"shortGroup": shortGroupName,
	"renderBody": renderBodyHTML,
}

const htmlTemplate = `<!DOCTYPE html>
<html lang="it">
<head>
	<meta charset="UTF-8">
	<meta name="viewport" content="width=device-width, initial-scale=1.0">
	<title>nurigeul (누리글) • NNTP Web Reader</title>
	<style>
		:root {
			--beos-bg: #d8d8d8;
			--beos-panel: #e4e4e4;
			--beos-surface: #ffffff;
			--beos-ink: #1a1a1a;
			--beos-muted: #5a5a5a;
			--beos-border: #8e8e8e;
			--beos-light: #f6f6f6;
			--beos-title: #336699;
			--beos-title-dark: #254d75;
			--beos-accent: #ffcc00;
			--beos-accent-ink: #1a1a1a;
			--beos-select: #cfe0f5;
			--beos-danger: #b42318;
		}
		* { box-sizing: border-box; }
		body { font-family: system-ui, -apple-system, "Segoe UI", sans-serif; margin: 0; display: flex; height: 100vh; color: var(--beos-ink); background: var(--beos-bg); overflow: hidden; }
		.groups-pane { width: clamp(200px, 18vw, 310px); min-width: 180px; max-width: 460px; resize: horizontal; overflow: hidden; background: var(--beos-panel); color: var(--beos-ink); display: flex; flex-direction: column; flex-shrink: 0; border-right: 1px solid var(--beos-border); }
		.groups-header { padding: 11px 14px; font-weight: 700; background: var(--beos-title); color: #ffffff; font-size: 1.0em; letter-spacing: 0.3px; display: flex; align-items: baseline; gap: 6px; border-bottom: 1px solid var(--beos-title-dark); }
		.groups-header span { font-size: 0.8em; font-weight: 500; color: var(--beos-accent); }
		.sync-status { padding: 7px 14px; background: var(--beos-bg); color: var(--beos-muted); font-size: 0.75em; border-top: 1px solid var(--beos-border); }
		.group-list { flex: 1; overflow-y: auto; background: var(--beos-panel); }
		.group-item { display: flex; justify-content: space-between; align-items: center; gap: 8px; padding: 11px 14px; color: var(--beos-ink); text-decoration: none; font-size: 0.9em; border-bottom: 1px solid #c6c6c6; min-height: 42px; }
		.group-item:hover { background: var(--beos-light); }
		.group-item.active { background: var(--beos-title); color: #ffffff; font-weight: 600; }
		.group-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
		.group-name-short { display: none; }
		.badge { flex-shrink: 0; background: var(--beos-bg); color: var(--beos-ink); border: 1px solid var(--beos-border); padding: 1px 7px; border-radius: 3px; font-size: 0.78em; }
		.group-item.active .badge { background: var(--beos-accent); color: var(--beos-accent-ink); border-color: var(--beos-title-dark); font-weight: 700; }
		.sub-form { padding: 11px; background: var(--beos-bg); border-top: 1px solid var(--beos-border); }
		.sub-form input { width: 100%; padding: 8px 10px; border-radius: 2px; border: 1px solid var(--beos-border); background: var(--beos-surface); color: var(--beos-ink); font-size: 16px; margin-bottom: 8px; }
		.sub-form button { width: 100%; padding: 8px; background: var(--beos-accent); color: var(--beos-accent-ink); border: 1px solid #7a6200; border-radius: 2px; cursor: pointer; font-size: 0.88em; font-weight: 700; min-height: 38px; }
		.sub-form button:hover { background: #ffd633; }

		.threads-pane { width: 35%; min-width: 0; border-right: 1px solid var(--beos-border); overflow-y: auto; background: var(--beos-panel); flex-shrink: 0; }
		header { padding: 10px 14px; background: var(--beos-title); color: #ffffff; display: flex; justify-content: space-between; align-items: center; gap: 8px; position: sticky; top: 0; z-index: 10; min-height: 50px; border-bottom: 1px solid var(--beos-title-dark); }
		.header-title { display: flex; align-items: center; gap: 8px; overflow: hidden; min-width: 0; }
		.header-title strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
		.actions { display: flex; gap: 6px; flex-shrink: 0; align-items: center; }
		.btn { background: var(--beos-panel); color: var(--beos-ink); border: 1px solid #1b3652; padding: 5px 10px; border-radius: 2px; text-decoration: none; font-size: 0.82em; font-weight: 600; cursor: pointer; display: inline-flex; align-items: center; justify-content: center; white-space: nowrap; min-height: 30px; box-shadow: inset 1px 1px 0 var(--beos-light); }
		.btn:hover { background: var(--beos-light); }
		.btn-danger { background: var(--beos-danger); color: #ffffff; border-color: #7a150e; box-shadow: none; }
		.btn-danger:hover { background: #991b1b; }
		.btn-primary { background: var(--beos-accent); color: var(--beos-accent-ink); border-color: #7a6200; font-weight: 700; padding: 8px 14px; }
		.btn-primary:hover { background: #ffd633; }
		.mobile-back { display: none; }
		.pane-toggle { background: transparent; color: #ffffff; border: 1px solid rgba(255,255,255,0.55); border-radius: 2px; cursor: pointer; font-size: 13px; line-height: 1; padding: 3px 7px; }
		.pane-toggle:hover { background: rgba(255,255,255,0.18); }
		.pane-expand { display: none; }
		@media (min-width: 769px) {
			body.groups-collapsed .groups-pane { display: none; }
			body.groups-collapsed .pane-expand { display: inline-flex; }
		}

		.search-bar { display: flex; gap: 6px; padding: 8px 12px; background: var(--beos-bg); border-bottom: 1px solid var(--beos-border); }
		.search-bar input { flex: 1; padding: 6px 10px; border: 1px solid var(--beos-border); border-radius: 2px; font-size: 0.88em; background: var(--beos-surface); color: var(--beos-ink); }
		.search-bar button, .search-bar a { padding: 6px 10px; background: var(--beos-panel); color: var(--beos-ink); border: 1px solid var(--beos-border); border-radius: 2px; font-size: 0.82em; font-weight: 600; cursor: pointer; text-decoration: none; display: inline-flex; align-items: center; }
		.search-bar button { background: var(--beos-accent); border-color: #7a6200; }
		.search-bar a:hover { background: var(--beos-light); }

		.item { display: block; padding: 11px 14px; border-bottom: 1px solid #c6c6c6; text-decoration: none; color: #000000; min-height: 46px; background: #ffffff; }
		.item:hover { background: #f2f2f2; }
		.item.active { background: var(--beos-select); border-left: none; }
		.item.reply { background: #ffffff; border-left: 3px solid var(--beos-border); color: #000000; }
		.item.reply.active { background: var(--beos-select); border-left: none; }
		.item.mine { background: #fffdf5; border-left: 4px solid #eab308; }
		.item.mine:hover { background: #fef9e3; }
		.item.mine.active { background: var(--beos-select); border-left: none; }
		.item.mine.read .subject { color: #7a6210; }
		.mine-badge { display: inline-block; background: #eab308; color: #1f1600; font-size: 0.72em; font-weight: 700; padding: 1px 5px; border-radius: 2px; margin-left: 6px; vertical-align: middle; text-transform: uppercase; letter-spacing: 0.03em; }
		.item.reply-to-mine { border-left: 4px solid #15803d; }
		.reply-mine-badge { display: inline-block; background: #15803d; color: #ffffff; font-size: 0.70em; font-weight: 700; padding: 1px 5px; border-radius: 2px; margin-left: 6px; vertical-align: middle; letter-spacing: 0.02em; }
		.msg-header.mine { background: #fff8e1; border-left: 4px solid #c98a00; padding: 12px 14px; border-bottom: 1px solid #e0c370; }
		.tree-marker { color: var(--beos-muted); font-family: monospace; margin-right: 4px; }
		.thread-row { display: flex; align-items: stretch; border-bottom: 1px solid #c6c6c6; }
		.thread-row.collapsed-hidden { display: none; }
		.thread-row > a.item, .thread-row > div.item { flex: 1; border-bottom: none; min-width: 0; }
		.thread-row.reply-row > a.item, .thread-row.reply-row > div.item { padding-left: 24px; }
		.thread-row[data-depth="2"] > a.item, .thread-row[data-depth="2"] > div.item { padding-left: 40px; }
		.thread-row[data-depth="3"] > a.item, .thread-row[data-depth="3"] > div.item { padding-left: 56px; }
		.thread-row[data-depth="4"] > a.item, .thread-row[data-depth="4"] > div.item { padding-left: 72px; }
		.thread-toggle { width: 28px; flex-shrink: 0; border: none; background: var(--beos-bg); color: var(--beos-ink); cursor: pointer; font-size: 11px; display: flex; align-items: center; justify-content: center; padding: 0; border-right: 1px solid #c6c6c6; }
		.thread-toggle:hover { background: var(--beos-accent); }
		.thread-toggle.placeholder { cursor: default; pointer-events: none; color: transparent; background: var(--beos-panel); }
		.subject, .subj { font-weight: 700; margin-bottom: 3px; color: #000000; font-size: 0.93em; overflow-wrap: anywhere; }
		.meta { overflow-wrap: anywhere; }
		.item:not(.read) .subj { color: #000000; font-weight: 700; }
		.item:not(.read) .meta { color: #000000; }
		.item.read { background: #ffffff; color: #777777; opacity: 1; }
		.item.read .subj { font-weight: 400; color: #777777; }
		.item.read .meta { color: #888888; }
		.item.mine.read .subj { color: #7a6210; }
		.thread-row > a.item.active,
		.thread-row[data-depth="0"] > a.item.active,
		.item.active,
		.item.read.active,
		.item.reply.read.active,
		.item.mine.read.active,
		.item.reply-to-mine.active { background: var(--beos-select); border-left: none; }
		.item.killed-placeholder { opacity: 0.6; font-style: italic; background: var(--beos-surface); color: var(--beos-muted); cursor: default; }
		.meta { font-size: 0.79em; color: var(--beos-muted); }

		.content-pane { flex: 1; min-width: 0; padding: 22px; overflow-y: auto; background: var(--beos-surface); }
		.msg-header { border-bottom: 1px solid var(--beos-border); padding-bottom: 14px; margin-bottom: 18px; display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
		.actions-row { display: flex; flex-wrap: nowrap; align-items: center; gap: 6px; flex-shrink: 0; }
		.actions-row .btn { padding: 4px 8px; font-size: 0.78em; white-space: nowrap; }
		.btn-kill { background: #2c2c2c; color: #f5f5f5; border-color: #111111; font-size: 0.9em; line-height: 1; }
		.btn-kill:hover:not(:disabled) { background: #8f1d1d; border-color: #5c1010; color: #ffffff; }
		.btn-kill.killed, .btn-kill:disabled { background: #5c1010; border-color: #3d0909; color: #f3c6c6; opacity: 0.75; cursor: default; }
		.msg-header h2 { margin: 0 0 8px 0; font-size: 1.22em; color: var(--beos-title-dark); }
		pre a { color: var(--beos-title); overflow-wrap: anywhere; }
		pre { white-space: pre-wrap; word-wrap: break-word; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.91em; line-height: 1.55; color: var(--beos-ink); }
		.alert { padding: 11px 14px; font-size: 0.9em; margin-bottom: 14px; border-radius: 2px; border: 1px solid var(--beos-border); }
		.error { background: #fde8e8; color: var(--beos-danger); border-color: #d98282; }
		.success { background: #eef6e8; color: #245318; border-color: #88b077; }
		.form-group { margin-bottom: 14px; }
		label { display: block; font-weight: 600; margin-bottom: 5px; font-size: 0.9em; color: var(--beos-ink); }
		input[type="text"], textarea { width: 100%; padding: 9px 11px; border: 1px solid var(--beos-border); border-radius: 2px; font-family: inherit; font-size: 16px; background: var(--beos-surface); color: var(--beos-ink); }
		textarea { font-family: ui-monospace, monospace; height: 240px; resize: vertical; }


		/* Schermi sotto il Full HD: colonne piu strette, nomi abbreviati. */
		@media (max-width: 1599px) {
			.groups-pane { width: 232px !important; min-width: 190px; }
			.threads-pane { width: 31%; }
			.content-pane { padding: 16px; }
			.group-item { padding: 9px 11px; }
			.item { padding: 9px 11px; }
			.btn { padding: 5px 8px; }
		}
		@media (max-width: 1366px) {
			.groups-pane { width: 202px !important; min-width: 168px; }
			.threads-pane { width: 29%; }
			.groups-header { padding: 9px 10px; font-size: 0.92em; }
			.group-item { padding: 8px 10px; font-size: 0.85em; min-height: 36px; }
			.sync-status { padding: 6px 10px; overflow-wrap: anywhere; }
			.sub-form { padding: 8px; }
			.item { padding: 8px 10px; min-height: 40px; }
			.thread-row.reply-row > a.item, .thread-row.reply-row > div.item { padding-left: 18px; }
			.thread-row[data-depth="2"] > a.item, .thread-row[data-depth="2"] > div.item { padding-left: 30px; }
			.thread-row[data-depth="3"] > a.item, .thread-row[data-depth="3"] > div.item { padding-left: 42px; }
			.thread-row[data-depth="4"] > a.item, .thread-row[data-depth="4"] > div.item { padding-left: 54px; }
			header { padding: 8px 10px; flex-wrap: wrap; }
			.actions { flex-wrap: wrap; justify-content: flex-end; }
			.msg-header { flex-wrap: wrap; }
			.actions-row { flex-wrap: wrap; }
			.content-pane { padding: 14px; }
			pre { font-size: 0.86em; }
		}
		@media (max-width: 1100px) {
			.groups-pane { width: 170px !important; min-width: 148px; }
			.threads-pane { width: 28%; }
			.group-name-full { display: none; }
			.group-name-short { display: inline; }
			.group-item { font-size: 0.82em; }
			.badge { padding: 0 5px; font-size: 0.72em; }
			.groups-header .about-link { display: none; }
			.subject, .subj { font-size: 0.88em; }
			.meta { font-size: 0.74em; }
		}
		@media (max-width: 900px) {
			.groups-pane { width: 150px !important; min-width: 132px; }
			.threads-pane { width: 30%; }
			.group-item { padding: 7px 8px; }
			.sub-form input { font-size: 14px; padding: 7px 8px; }
			.content-pane { padding: 12px; }
		}
		@media (max-width: 768px) {
			.groups-pane, .threads-pane, .content-pane {
				display: none;
				width: 100%;
				height: 100vh;
				border-right: none;
			}
			body.view-groups .groups-pane { display: flex; width: 100% !important; min-width: 0; }
			.group-name-full { display: inline; }
			.group-name-short { display: none; }
			.pane-toggle, .pane-expand { display: none !important; }
			.groups-header .about-link { display: inline; }
			body.view-threads .threads-pane { display: block; }
			body.view-content .content-pane { display: block; padding: 16px; }
			.mobile-back { display: inline-flex; }
			.msg-header { flex-direction: column; }
			.msg-header .actions-row { display: flex; flex-direction: row; flex-wrap: nowrap; align-items: center; justify-content: flex-end; gap: 6px; width: auto; margin-top: 6px; }
			.msg-header .actions-row .btn { padding: 4px 7px; font-size: 0.74em; white-space: nowrap; }
		}
	</style>
</head>
<body class="view-{{.MobileView}}">
	<div class="groups-pane">
		<div class="groups-header" style="display:flex;justify-content:space-between;align-items:center;"><span>nurigeul <span>누리글</span> <span style="font-size:0.72em;opacity:0.85;font-weight:400;margin-left:4px;">v{{.Version}}</span></span><div style="display:flex;align-items:center;gap:10px;"><button type="button" id="groups-collapse-btn" class="pane-toggle" title="Nascondi la lista dei gruppi" aria-label="Nascondi la lista dei gruppi">&laquo;</button><a class="about-link" href="{{.RepoURL}}" target="_blank" rel="noopener noreferrer" title="About / GitHub" style="color:#ffffff;text-decoration:none;font-size:12px;font-weight:600;">About</a><a href="/?config=1" title="Configurazione" style="color:#ffcc00;text-decoration:none;font-size:16px;font-weight:700;">⚙</a></div></div>
		<div class="group-list" id="group-list">
			{{range .Groups}}
			<a class="group-item {{if eq .Name $.CurrentGroup}}active{{end}}" href="/?group={{.Name}}" data-group="{{.Name}}" title="{{.Name}}">
				<span class="group-name"><span class="group-name-full">{{.Name}}</span><span class="group-name-short">{{shortGroup .Name}}</span></span>
				<span class="badge" style="{{if eq .UnreadCount 0}}display:none;{{end}}">{{.UnreadCount}}</span>
			</a>
			{{end}}
		</div>
		<div class="sync-status" id="sync-status">Ultimo sync: {{.LastSyncTime}}</div>
		<form class="sub-form" method="POST" action="/subscribe">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
			<input type="text" name="group" placeholder="es. php.announce" required>
			<button type="submit">+ Iscriviti</button>
		</form>
	</div>

	<div class="threads-pane">
		<header>
			<div class="header-title">
				<a class="btn mobile-back" href="/?view=groups">← Gruppi</a>
				<strong>{{.CurrentGroup}}</strong>
			</div>
			<div class="actions">
				<button type="button" id="groups-expand-btn" class="btn pane-expand" title="Mostra la lista dei gruppi">&raquo; Gruppi</button>
				<a class="btn" id="new-msg-btn" href="/?group={{.CurrentGroup}}&compose=1" title="Nuovo messaggio (n)">+ Nuovo</a>
				<form method="POST" action="/mark-read" style="display:inline;margin:0;">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn" title="Segna tutti come letti">✓ Letti</button>
				</form>
				<form method="POST" action="/mark-unread" style="display:inline;margin:0;">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn" title="Segna tutti come non letti">↺ Non letti</button>
				</form>
				<button type="button" class="btn" id="collapse-all-threads" title="Collassa tutti i thread">▸ Tutti</button>
				<button type="button" class="btn" id="expand-all-threads" title="Espandi tutti i thread">▾ Tutti</button>
				<form method="POST" action="/sync" style="display:inline;margin:0;"><input type="hidden" name="csrf_token" value="{{.CSRFToken}}"><input type="hidden" name="group" value="{{.CurrentGroup}}"><button type="submit" class="btn" title="Sincronizza ora">↻</button></form>
				<form method="POST" action="/unsubscribe" style="display:inline;margin:0;" onsubmit="return confirm('Disiscriversi da {{.CurrentGroup}} ed eliminare i messaggi locali?');">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn btn-danger" title="Disiscriviti">✕</button>
				</form>
			</div>
		</header>
		{{if .CurrentGroup}}
		<form class="search-bar" method="GET" action="/">
			<input type="hidden" name="group" value="{{.CurrentGroup}}">
			<input type="text" id="search-input" name="q" value="{{.SearchQuery}}" placeholder="Cerca oggetto, autore o testo... ( / )">
			<button type="submit">Cerca</button>
			{{if .SearchQuery}}<a href="/?group={{.CurrentGroup}}">✕</a>{{end}}
		</form>
		{{end}}
		{{range $i, $art := .Articles}}
		{{$hasNext := lt (add $i 1) (len $.Articles)}}
		{{$nextDepth := 0}}
		{{if $hasNext}}{{$nextArt := index $.Articles (add $i 1)}}{{$nextDepth = $nextArt.Depth}}{{end}}
		{{$isRoot := eq $art.Depth 0}}
		{{$hasChildren := and $isRoot $hasNext (gt $nextDepth 0)}}
		<div class="thread-row {{if gt $art.Depth 0}}reply-row{{end}}" data-num="{{$art.Number}}" data-depth="{{$art.Depth}}">
			{{if $hasChildren}}
			<button type="button" class="thread-toggle" data-root="{{$art.Number}}" aria-expanded="true" title="Comprimi/espandi thread">▾</button>
			{{else if $isRoot}}
			<span class="thread-toggle placeholder" aria-hidden="true">•</span>
			{{end}}
			{{if $art.KilledPlaceholder}}
			<div class="item {{if gt $art.Depth 0}}reply{{end}} killed-placeholder" title="Messaggio nascosto dal killfile">
				<div class="subj">{{if gt $art.Depth 0}}↳ {{end}}[messaggio nascosto]</div>
				<div class="meta">killfile • {{$art.Date}}</div>
			</div>
			{{else}}
			<a class="item {{if gt $art.Depth 0}}reply{{end}} {{if isMine $art.Author $.DefaultFrom}}mine{{end}} {{if $art.ReplyToMine}}reply-to-mine{{end}} {{if $art.Read}}read{{end}} {{if and $.SelectedArticle (eq $art.Number $.SelectedArticle.Number)}}active{{end}}" href="/?group={{urlquery $.CurrentGroup}}&msg={{$art.Number}}">
				<div class="subj">{{if gt $art.Depth 0}}↳ {{end}}{{$art.Subject}}</div>
				<div class="meta">{{$art.Author}}{{if isMine $art.Author $.DefaultFrom}}<span class="mine-badge">Tu</span>{{end}}{{if $art.ReplyToMine}}<span class="reply-mine-badge">↻ A te</span>{{end}} • {{$art.Date}}</div>
			</a>
			{{end}}
		</div>
		{{end}}
		{{if .ArticlesHasMore}}
		<div style="padding:12px;text-align:center;">
			<a class="btn" href="/?group={{urlquery .CurrentGroup}}{{if .SearchQuery}}&q={{urlquery .SearchQuery}}{{end}}&show={{.NextArticles}}">Mostra messaggi più vecchi</a>
		</div>
		{{end}}
	</div>

	<div class="content-pane">
		{{if .Error}}<div class="alert error">{{.Error}}</div>{{end}}
		{{if .Success}}<div class="alert success">{{.Success}}</div>{{end}}

		{{if .ConfigMode}}
			<div style="margin-bottom: 15px;">
				<a class="btn mobile-back" style="background:#6b7280;" href="/?group={{.CurrentGroup}}">← Indietro</a>
			</div>
			<h2>Configurazione</h2>
			<form method="POST" action="/config" style="display:flex;flex-direction:column;gap:12px;max-width:600px;">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Server NNTP (host:porta)
					<input type="text" id="nntp-server-input" name="nntp_server" value="{{.Config.NNTPServer}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" id="use-tls-checkbox" name="use_tls" value="1" {{if .Config.UseTLS}}checked{{end}}>
					Usa TLS
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" id="use-starttls-checkbox" name="use_starttls" value="1" {{if .Config.UseStartTLS}}checked{{end}}>
					Usa STARTTLS (TLS sulla porta 119, alternativo a TLS)
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Utente NNTP (opzionale)
					<input type="text" name="nntp_user" value="{{.Config.NNTPUser}}" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Password NNTP (opzionale, lascia vuoto per non cambiarla)
					<input type="password" name="nntp_pass" value="" autocomplete="new-password" placeholder="••••••••" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" name="clear_nntp_pass" value="1">
					Rimuovi la password salvata
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Nome utente (mittente)
					<input type="text" name="default_name" value="{{.Config.DefaultName}}" autocomplete="name" placeholder="es. Mario Rossi" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Email (mittente)
					<input type="text" name="default_email" value="{{.Config.DefaultEmail}}" autocomplete="email" inputmode="email" placeholder="es. mario@example.com" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Firma (supporta più righe)
					<textarea name="signature" rows="3" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;font-family:monospace;">{{.Config.Signature}}</textarea>
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Utenti nascosti / Killfile (uno per riga: nome o email)
					<textarea name="killfile" rows="3" placeholder="troll@example.com&#10;Nome Utente" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;font-family:monospace;">{{.KillfileText}}</textarea>
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Intervallo sync (secondi, min. 15)
					<input type="number" name="sync_interval_sec" min="15" value="{{.Config.SyncIntervalSec}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Numero massimo di messaggi da scaricare
					<input type="number" name="max_articles" min="1" value="{{.Config.MaxArticles}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Articoli locali da conservare per gruppo (0 = illimitati)
					<input type="number" name="keep_articles" min="0" value="{{.Config.KeepArticles}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Percorso database SQLite (riavvio richiesto)
					<input type="text" name="db_path" value="{{.Config.DBPath}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Indirizzo ascolto HTTP (riavvio richiesto)
					<input type="text" name="listen_addr" value="{{.Config.ListenAddr}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" name="open_browser" value="1" {{if .Config.OpenBrowser}}checked{{end}}>
					Apri browser automaticamente all'avvio
				</label>
				<div style="display:flex;gap:10px;margin-top:6px;">
					<button type="submit" class="btn btn-primary">Salva configurazione</button>
					<a class="btn" style="background:#6b7280;" href="/?group={{.CurrentGroup}}">Annulla</a>
				</div>
			</form>
		{{else if .ComposeMode}}
			<div style="margin-bottom: 15px;">
				<a class="btn mobile-back" style="background:#6b7280;" href="/?group={{.CurrentGroup}}">← Indietro</a>
			</div>
			<h2>{{if .ReplyTo}}Rispondi a: {{.ReplyTo.Subject}}{{else}}Nuovo messaggio in {{.CurrentGroup}}{{end}}</h2>
			<form method="POST" action="/post" id="compose-form" data-draft-key="{{.CurrentGroup}}|{{if .ReplyTo}}reply-{{.ReplyTo.Number}}{{else}}new{{end}}">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
				<input type="hidden" name="group" value="{{.CurrentGroup}}">
				{{if .ReplyTo}}
					<input type="hidden" name="references" value="{{if .ReplyTo.References}}{{.ReplyTo.References}} {{end}}{{.ReplyTo.MessageID}}">
				{{end}}
				<div class="form-group">
					<label>Mittente (From)</label>
					<input type="text" name="from" value="{{.DefaultFrom}}" required>
				</div>
				<div class="form-group">
					<label>Oggetto (Subject)</label>
					<input type="text" name="subject" value="{{if .ReplyTo}}{{if not (hasPrefix .ReplyTo.Subject "Re:")}}Re: {{end}}{{.ReplyTo.Subject}}{{end}}" required>
				</div>
				<div class="form-group">
					<label>Messaggio</label>
					<textarea name="body" required>{{if .ReplyTo}}Il {{.ReplyTo.Date}}, {{.ReplyTo.Author}} ha scritto:
{{.QuotedBody}}{{end}}</textarea>
				</div>
				<div class="actions">
					<button type="submit" class="btn btn-primary">Pubblica su Usenet</button>
					<button type="button" class="btn" id="discard-draft-btn" style="background:#6b7280;">Scarta bozza</button>
					<span id="draft-status" style="align-self:center;color:#6b7280;font-size:0.9em;"></span>
					<a href="/?group={{.CurrentGroup}}" class="btn" style="background:#6b7280; padding:8px 14px;">Annulla</a>
				</div>
			</form>

		{{else if .SelectedArticle}}
			<div class="msg-header {{if isMine .SelectedArticle.Author .DefaultFrom}}mine{{end}}">
				<div>
					<h2>{{.SelectedArticle.Subject}}</h2>
					<div class="meta">Da: <strong>{{.SelectedArticle.Author}}</strong>{{if isMine .SelectedArticle.Author .DefaultFrom}}<span class="mine-badge">Tu</span>{{end}} • Data: {{.SelectedArticle.Date}}</div>
				</div>
				<div class="actions-row">
					<a class="btn mobile-back" style="background:#6b7280;" href="/?group={{.CurrentGroup}}">← Discussioni</a>
					<button type="button" class="btn" id="toggle-headers-btn" onclick="toggleMessageHeaders()">Mostra header</button>
					<form method="POST" action="/kill" style="display:inline;margin:0;" onsubmit="return confirm('Nascondere tutti i messaggi di questo utente (killfile)?');">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
						<input type="hidden" name="group" value="{{.CurrentGroup}}">
						<input type="hidden" name="author" value="{{.SelectedArticle.Author}}">
						{{if .SelectedKilled}}
						<button type="submit" class="btn btn-kill killed" disabled title="Utente già nel killfile">☠ Già nascosto</button>
						{{else}}
						<button type="submit" class="btn btn-kill" title="Nascondi utente (killfile)">☠</button>
						{{end}}
					</form>
					<a class="btn btn-primary" id="reply-btn" href="/?group={{.CurrentGroup}}&reply={{.SelectedArticle.Number}}" title="Rispondi (r)">Rispondi</a>
				</div>
			</div>
			<div id="msg-headers-box" style="display:none;background:var(--beos-panel);border:1px solid var(--beos-border);border-radius:2px;padding:12px 14px;margin-bottom:16px;font-family:ui-monospace,SFMono-Regular,monospace;font-size:0.84em;line-height:1.5;">
				<div><strong>Newsgroups:</strong> {{.CurrentGroup}}</div>
				<div><strong>Number:</strong> {{.SelectedArticle.Number}}</div>
				<div><strong>From:</strong> {{.SelectedArticle.Author}}</div>
				<div><strong>Subject:</strong> {{.SelectedArticle.Subject}}</div>
				<div><strong>Date:</strong> {{.SelectedArticle.Date}}</div>
				<div><strong>Message-ID:</strong> {{if .SelectedArticle.MessageID}}{{.SelectedArticle.MessageID}}{{else}}(non disponibile){{end}}</div>
				<div><strong>User-Agent:</strong> {{if .SelectedArticle.UserAgent}}{{.SelectedArticle.UserAgent}}{{else}}(non disponibile){{end}}</div>
				{{if .SelectedArticle.References}}<div><strong>References:</strong> {{.SelectedArticle.References}}</div>{{end}}
			</div>
			<pre>{{renderBody .SelectedArticle.Body}}</pre>

		{{else}}
			<p style="color:#6b7280;">Benvenuto su <strong>nurigeul NNTP newsreader</strong>. Scegli un newsgroup nella colonna a sinistra o seleziona una discussione per leggerla.</p>
		{{end}}
	</div>

	<script>
		function toggleMessageHeaders() {
			const box = document.getElementById('msg-headers-box');
			const btn = document.getElementById('toggle-headers-btn');
			if (!box || !btn) return;
			const isHidden = box.style.display === 'none' || !box.style.display;
			box.style.display = isHidden ? 'block' : 'none';
			btn.textContent = isHidden ? 'Nascondi header' : 'Mostra header';
		}

		const threadsPane = document.querySelector('.threads-pane');
		const groupParam = new URLSearchParams(location.search).get('group') || 'default';
		if (threadsPane) {
			const groupKey = 'scroll_' + groupParam;
			const collapseKey = 'collapsed_' + groupParam;
			let collapsedRoots = new Set();
			try {
				const raw = sessionStorage.getItem(collapseKey);
				if (raw) collapsedRoots = new Set(JSON.parse(raw));
			} catch (e) {}

			const applyCollapseState = () => {
				const rows = Array.from(threadsPane.querySelectorAll('.thread-row'));
				let currentRoot = null;
				let hideReplies = false;
				rows.forEach(row => {
					const depth = parseInt(row.dataset.depth || '0', 10);
					const num = row.dataset.num;
					if (depth === 0) {
						currentRoot = num;
						hideReplies = collapsedRoots.has(currentRoot);
						row.classList.remove('collapsed-hidden');
						const btn = row.querySelector('.thread-toggle[data-root]');
						if (btn) {
							btn.textContent = hideReplies ? '▸' : '▾';
							btn.setAttribute('aria-expanded', hideReplies ? 'false' : 'true');
						}
					} else {
						row.classList.toggle('collapsed-hidden', hideReplies);
					}
				});
				const activeRow = threadsPane.querySelector('.item.active')?.closest('.thread-row');
				if (activeRow && activeRow.classList.contains('collapsed-hidden')) {
					let prev = activeRow.previousElementSibling;
					while (prev) {
						if (parseInt(prev.dataset.depth || '0', 10) === 0) {
							collapsedRoots.delete(prev.dataset.num);
							sessionStorage.setItem(collapseKey, JSON.stringify(Array.from(collapsedRoots)));
							applyCollapseState();
							break;
						}
						prev = prev.previousElementSibling;
					}
				}
			};

			const saveCollapseState = () => {
				try {
					sessionStorage.setItem(collapseKey, JSON.stringify(Array.from(collapsedRoots)));
				} catch (e) {}
			};

			const collapseAllBtn = document.getElementById('collapse-all-threads');
			const expandAllBtn = document.getElementById('expand-all-threads');

			if (collapseAllBtn) {
				collapseAllBtn.addEventListener('click', () => {
					collapsedRoots.clear();
					threadsPane.querySelectorAll('.thread-toggle[data-root]').forEach(btn => {
						if (btn.dataset.root) collapsedRoots.add(btn.dataset.root);
					});
					saveCollapseState();
					applyCollapseState();
				});
			}

			if (expandAllBtn) {
				expandAllBtn.addEventListener('click', () => {
					collapsedRoots.clear();
					saveCollapseState();
					applyCollapseState();
				});
			}

			threadsPane.querySelectorAll('.thread-toggle[data-root]').forEach(btn => {
				btn.addEventListener('click', (e) => {
					e.preventDefault();
					e.stopPropagation();
					const root = btn.dataset.root;
					if (collapsedRoots.has(root)) {
						collapsedRoots.delete(root);
					} else {
						collapsedRoots.add(root);
					}
					sessionStorage.setItem(collapseKey, JSON.stringify(Array.from(collapsedRoots)));
					applyCollapseState();
				});
			});

			applyCollapseState();

			const saved = sessionStorage.getItem(groupKey);
			if (saved !== null) {
				threadsPane.scrollTop = parseInt(saved, 10);
			}
			threadsPane.addEventListener('scroll', () => {
				sessionStorage.setItem(groupKey, threadsPane.scrollTop);
			}, { passive: true });
		}

		setInterval(async () => {
			try {
				const res = await fetch('/api/status');
				if (!res.ok) return;
				const data = await res.json();
				document.getElementById('sync-status').textContent = 'Ultimo sync: ' + data.last_sync;
				const unreadMap = new Map(data.groups.map(g => [g.name, g.unread_count]));
				document.querySelectorAll('.group-item').forEach(item => {
					const name = item.dataset.group;
					if (unreadMap.has(name)) {
						const count = unreadMap.get(name);
						const badge = item.querySelector('.badge');
						if (badge) {
							badge.textContent = count;
							badge.style.display = count > 0 ? 'inline-block' : 'none';
						}
					}
				});
			} catch (e) {}
		}, 30000);
		const tlsCheckbox = document.getElementById('use-tls-checkbox');
		const nntpServerInput = document.getElementById('nntp-server-input');
		if (tlsCheckbox && nntpServerInput) {
			tlsCheckbox.addEventListener('change', () => {
				const val = nntpServerInput.value.trim();
				if (!val) return;
				const targetPort = tlsCheckbox.checked ? '563' : '119';
				if (val.endsWith(':119') && tlsCheckbox.checked) {
					nntpServerInput.value = val.slice(0, -4) + ':563';
				} else if (val.endsWith(':563') && !tlsCheckbox.checked) {
					nntpServerInput.value = val.slice(0, -4) + ':119';
				} else if (!val.includes(':')) {
					nntpServerInput.value = val + ':' + targetPort;
				}
			});
		}
	</script>
<script>
(function() {
  // Keep the token in every form fresh: if nurigeul was restarted with
  // a different token while this tab stayed open, or the browser
  // restored the page from its back/forward cache, the forms would
  // otherwise submit a stale token and be rejected.
  function refreshCSRFToken() {
    fetch('/api/csrf-token').then(function(res) {
      if (!res.ok) return null;
      return res.json();
    }).then(function(data) {
      if (!data || !data.csrf_token) return;
      document.querySelectorAll('input[name="csrf_token"]').forEach(function(input) {
        input.value = data.csrf_token;
      });
    }).catch(function() {});
  }
  window.addEventListener('pageshow', function(event) {
    if (event.persisted) refreshCSRFToken();
  });
  window.addEventListener('focus', refreshCSRFToken);
  document.addEventListener('visibilitychange', function() {
    if (!document.hidden) refreshCSRFToken();
  });
})();
</script>
<script>
(function() {
  var pane = document.querySelector('.groups-pane');
  if (!pane) return;
  var key = 'nurigeul_groups_pane_w';
  var collapseKey = 'nurigeul_groups_collapsed';
  // La larghezza salvata vale solo su schermi larghi: sotto i 1600px
  // comandano le media query, cosi la preferenza non viene sovrascritta.
  function isWide() { return window.matchMedia('(min-width: 1600px)').matches; }
  if (isWide()) {
    var saved = parseInt(localStorage.getItem(key) || '', 10);
    if (!isNaN(saved) && saved >= 180 && saved <= 460) {
      pane.style.width = saved + 'px';
    }
  }
  if (typeof ResizeObserver !== 'undefined') {
    var ro = new ResizeObserver(function() {
      if (!isWide()) return;
      var w = Math.round(pane.getBoundingClientRect().width);
      if (w >= 180 && w <= 460) localStorage.setItem(key, String(w));
    });
    ro.observe(pane);
  }
  function setCollapsed(collapsed) {
    document.body.classList.toggle('groups-collapsed', collapsed);
    try { localStorage.setItem(collapseKey, collapsed ? '1' : '0'); } catch (e) {}
  }
  try {
    if (localStorage.getItem(collapseKey) === '1') {
      document.body.classList.add('groups-collapsed');
    }
  } catch (e) {}
  var collapseBtn = document.getElementById('groups-collapse-btn');
  var expandBtn = document.getElementById('groups-expand-btn');
  if (collapseBtn) collapseBtn.addEventListener('click', function() { setCollapsed(true); });
  if (expandBtn) expandBtn.addEventListener('click', function() { setCollapsed(false); });
})();
</script>
<script>
(function() {
  // Draft autosave: subject and body of the compose form are kept in
  // localStorage per group/reply, so a reload or a crash does not lose
  // a long message. The draft is cleared on publish or on demand.
  var form = document.getElementById('compose-form');
  if (form) {
    var key = 'nurigeul_draft_' + (form.dataset.draftKey || 'new');
    var subject = form.querySelector('input[name="subject"]');
    var body = form.querySelector('textarea[name="body"]');
    var status = document.getElementById('draft-status');
    try {
      var saved = JSON.parse(localStorage.getItem(key) || 'null');
      if (saved && (saved.subject || saved.body)) {
        if (subject && saved.subject) subject.value = saved.subject;
        if (body && saved.body) body.value = saved.body;
        if (status) status.textContent = 'Bozza ripristinata';
      }
    } catch (e) {}
    var timer = null;
    function saveDraft() {
      try {
        localStorage.setItem(key, JSON.stringify({
          subject: subject ? subject.value : '',
          body: body ? body.value : ''
        }));
        if (status) status.textContent = 'Bozza salvata';
      } catch (e) {}
    }
    [subject, body].forEach(function(el) {
      if (!el) return;
      el.addEventListener('input', function() {
        clearTimeout(timer);
        timer = setTimeout(saveDraft, 400);
      });
    });
    form.addEventListener('submit', function() {
      try { localStorage.removeItem(key); } catch (e) {}
    });
    var discard = document.getElementById('discard-draft-btn');
    if (discard) discard.addEventListener('click', function() {
      try { localStorage.removeItem(key); } catch (e) {}
      if (subject) subject.value = '';
      if (body) body.value = '';
      if (status) status.textContent = 'Bozza scartata';
    });
  }

  // Keyboard shortcuts: j/k move in the thread list, Enter opens,
  // n new message, r reply, / search. Ignored while typing.
  var rows = Array.prototype.slice.call(document.querySelectorAll('.thread-row a.item'));
  var current = -1;
  rows.forEach(function(a, i) { if (a.classList.contains('active')) current = i; });
  function focusRow(i) {
    if (i < 0 || i >= rows.length) return;
    current = i;
    rows.forEach(function(a) { a.style.outline = ''; });
    rows[i].style.outline = '2px solid var(--beos-accent)';
    rows[i].scrollIntoView({ block: 'nearest' });
  }
  document.addEventListener('keydown', function(e) {
    var tag = (e.target && e.target.tagName) || '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === 'j') { focusRow(Math.min(current + 1, rows.length - 1)); }
    else if (e.key === 'k') { focusRow(Math.max(current - 1, 0)); }
    else if (e.key === 'Enter' && current >= 0 && rows[current]) { window.location = rows[current].href; }
    else if (e.key === 'n') { var b = document.getElementById('new-msg-btn'); if (b) window.location = b.href; }
    else if (e.key === 'r') { var r = document.getElementById('reply-btn'); if (r) window.location = r.href; }
    else if (e.key === '/') {
      var q = document.getElementById('search-input');
      if (q) { e.preventDefault(); q.focus(); }
    }
  });
})();
</script>

</body>
</html>`

func main() {
	cfg = loadConfig(configPath)
	initDB()
	defer db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go startBackgroundSync(ctx)

	tmpl := template.Must(template.New("index").Funcs(templateFuncs).Parse(htmlTemplate))

	mux := http.NewServeMux()
	// Lets an already-open page refresh the token in its forms (for
	// example after a restart with a different token, or a back/forward
	// cache restore) without losing what the user typed. Cross-origin
	// sites cannot read the response: no CORS headers are sent.
	mux.HandleFunc("/api/csrf-token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Metodo non consentito", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"csrf_token": csrfTokenValue()})
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Metodo non consentito", http.StatusMethodNotAllowed)
			return
		}
		syncStateMu.RLock()
		tStr := lastSyncTime.Format("15:04:05")
		if lastSyncTime.IsZero() {
			tStr = "in corso..."
		}
		syncStateMu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"last_sync": tStr,
			"groups":    getSubscriptions(),
		})
	})

	mux.HandleFunc("/mark-read", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		if group == "" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		res, err := db.Exec("UPDATE articles SET read = 1 WHERE group_name = ?", group)
		if err != nil {
			log.Printf("[DB] Errore mark-read %s: %v", group, err)
			http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&err="+url.QueryEscape("Errore salvataggio stato letti"), http.StatusSeeOther)
			return
		}
		affected, _ := res.RowsAffected()
		log.Printf("[DB] mark-read group=%s rows=%d", group, affected)
		http.Redirect(w, r, "/?group="+url.QueryEscape(group), http.StatusSeeOther)
	})

	mux.HandleFunc("/mark-unread", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		if group == "" {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		res, err := db.Exec("UPDATE articles SET read = 0 WHERE group_name = ?", group)
		if err != nil {
			log.Printf("[DB] Errore mark-unread %s: %v", group, err)
			http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&err="+url.QueryEscape("Errore salvataggio stato non letti"), http.StatusSeeOther)
			return
		}
		affected, _ := res.RowsAffected()
		log.Printf("[DB] mark-unread group=%s rows=%d", group, affected)
		http.Redirect(w, r, "/?group="+url.QueryEscape(group), http.StatusSeeOther)
	})

	mux.HandleFunc("/sync", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		if err := validateGroupName(group); err != nil {
			http.Redirect(w, r, "/?err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		if err := syncGroup(group); err != nil {
			log.Printf("[SYNC] group=%s op=manual_refresh time=%s err=%v", group, time.Now().Format(time.RFC3339), err)
			http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&err="+url.QueryEscape("Errore aggiornamento: "+err.Error()), http.StatusSeeOther)
			return
		}
		syncStateMu.Lock()
		lastSyncTime = time.Now()
		syncStateMu.Unlock()
		http.Redirect(w, r, "/?group="+url.QueryEscape(group), http.StatusSeeOther)
	})

	mux.HandleFunc("/subscribe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		if err := subscribeGroup(group); err != nil {
			http.Redirect(w, r, "/?err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&msg_ok="+url.QueryEscape("Iscrizione completata!"), http.StatusSeeOther)
	})

	mux.HandleFunc("/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := r.FormValue("group")
		if group != "" {
			if tx, err := db.Begin(); err != nil {
				log.Printf("[DB] Errore tx unsubscribe %s: %v", group, err)
			} else {
				if _, err := tx.Exec("DELETE FROM articles WHERE group_name = ?", group); err != nil {
					log.Printf("[DB] Errore unsubscribe art %s: %v", group, err)
					_ = tx.Rollback()
				} else if _, err := tx.Exec("DELETE FROM subscriptions WHERE group_name = ?", group); err != nil {
					log.Printf("[DB] Errore unsubscribe sub %s: %v", group, err)
					_ = tx.Rollback()
				} else if err := tx.Commit(); err != nil {
					log.Printf("[DB] Errore commit unsubscribe %s: %v", group, err)
				}
			}
		}
		http.Redirect(w, r, "/?view=groups", http.StatusSeeOther)
	})

	mux.HandleFunc("/post", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}

		group := r.FormValue("group")
		from := r.FormValue("from")
		subject := r.FormValue("subject")
		references := r.FormValue("references")
		body := r.FormValue("body")

		if err := postArticle(group, from, subject, references, body); err != nil {
			http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}

		time.Sleep(500 * time.Millisecond)
		if err := syncGroup(group); err != nil {
			log.Printf("[SYNC] group=%s op=subscribe time=%s err=%v", group, time.Now().Format(time.RFC3339), err)
		}
		http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&msg_ok="+url.QueryEscape("Messaggio pubblicato con successo!"), http.StatusSeeOther)
	})

	mux.HandleFunc("/kill", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		author := strings.TrimSpace(r.FormValue("author"))
		if author == "" {
			http.Redirect(w, r, "/?group="+url.QueryEscape(group), http.StatusSeeOther)
			return
		}
		entry := extractEmailAddr(author)
		if entry == "" {
			entry = author
		}
		cfgWriteMu.Lock()
		updated := getConfig()
		exists := false
		for _, k := range updated.Killfile {
			if strings.EqualFold(strings.TrimSpace(k), entry) {
				exists = true
				break
			}
		}
		if !exists {
			updated.Killfile = append(append([]string(nil), updated.Killfile...), entry)
			if err := saveConfig(configPath, updated); err != nil {
				log.Printf("[CONFIG] op=killfile group=%s entry=%q path=%s time=%s err=%v", group, entry, configPath, time.Now().Format(time.RFC3339), err)
				cfgWriteMu.Unlock()
				http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&err="+url.QueryEscape("Errore salvataggio killfile: "+err.Error()), http.StatusSeeOther)
				return
			}
			setConfig(updated)
		}
		cfgWriteMu.Unlock()
		msgOk := fmt.Sprintf("Utente aggiunto al killfile: %s", entry)
		http.Redirect(w, r, "/?group="+url.QueryEscape(group)+"&msg_ok="+url.QueryEscape(msgOk), http.StatusSeeOther)
	})

	mux.HandleFunc("/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/?config=1", http.StatusSeeOther)
			return
		}
		interval, err := strconv.Atoi(strings.TrimSpace(r.FormValue("sync_interval_sec")))
		if err != nil || interval < 15 {
			interval = 15
		}
		maxArticles, err := strconv.Atoi(strings.TrimSpace(r.FormValue("max_articles")))
		if err != nil || maxArticles < 1 {
			maxArticles = 60
		}
		keepArticles, err := strconv.Atoi(strings.TrimSpace(r.FormValue("keep_articles")))
		if err != nil || keepArticles < 0 {
			keepArticles = 0
		}
		old := getConfig()
		updated := Config{
			NNTPServer:      strings.TrimSpace(r.FormValue("nntp_server")),
			UseTLS:          r.FormValue("use_tls") == "1",
			UseStartTLS:     r.FormValue("use_starttls") == "1",
			NNTPUser:        strings.TrimSpace(r.FormValue("nntp_user")),
			NNTPPass:        r.FormValue("nntp_pass"),
			DefaultName:     strings.TrimSpace(r.FormValue("default_name")),
			DefaultEmail:    strings.TrimSpace(r.FormValue("default_email")),
			DefaultFrom:     strings.TrimSpace(r.FormValue("default_from")),
			Signature:       r.FormValue("signature"),
			DBPath:          strings.TrimSpace(r.FormValue("db_path")),
			ListenAddr:      strings.TrimSpace(r.FormValue("listen_addr")),
			SyncIntervalSec: interval,
			MaxArticles:     maxArticles,
			KeepArticles:    keepArticles,
			OpenBrowser:     r.FormValue("open_browser") == "1",
			Killfile:        parseKillfileText(r.FormValue("killfile")),
			LastGroup:       old.LastGroup,
		}
		// The saved password is never rendered back into the page: an
		// empty field keeps it, the checkbox removes it.
		if r.FormValue("clear_nntp_pass") == "1" {
			updated.NNTPPass = ""
		} else if updated.NNTPPass == "" {
			updated.NNTPPass = old.NNTPPass
		}
		// Separate name/email fields; fall back to the legacy combined
		// field when an old cached form is submitted.
		if updated.DefaultName == "" && updated.DefaultEmail == "" && updated.DefaultFrom != "" {
			updated.DefaultName, updated.DefaultEmail = parseFromIdentity(updated.DefaultFrom)
		}
		updated.DefaultFrom = composeFrom(updated.DefaultName, updated.DefaultEmail)
		if updated.NNTPServer == "" || updated.DefaultEmail == "" || updated.DBPath == "" || updated.ListenAddr == "" {
			http.Redirect(w, r, "/?config=1&err="+url.QueryEscape("Server, Email, DB e Indirizzo ascolto sono obbligatori"), http.StatusSeeOther)
			return
		}
		for _, check := range []error{
			validateNNTPUsername(updated.NNTPUser),
			validateNNTPPassword(updated.NNTPPass),
			validateNoCRLF("server NNTP", updated.NNTPServer),
			validateNoCRLF("nome utente", updated.DefaultName),
			validateEmail(updated.DefaultEmail),
			validateNoCRLF("percorso database", updated.DBPath),
			validateListenAddr(updated.ListenAddr),
		} {
			if check != nil {
				http.Redirect(w, r, "/?config=1&err="+url.QueryEscape(check.Error()), http.StatusSeeOther)
				return
			}
		}
		if strings.ContainsAny(updated.NNTPServer, " \t") {
			http.Redirect(w, r, "/?config=1&err="+url.QueryEscape("Server NNTP non valido: niente spazi"), http.StatusSeeOther)
			return
		}
		cfgWriteMu.Lock()
		// Re-read LastGroup under the write mutex so a concurrent
		// last-group save is not lost.
		updated.LastGroup = getConfig().LastGroup
		if err := saveConfig(configPath, updated); err != nil {
			log.Printf("[CONFIG] op=save path=%s time=%s err=%v", configPath, time.Now().Format(time.RFC3339), err)
			cfgWriteMu.Unlock()
			http.Redirect(w, r, "/?config=1&err="+url.QueryEscape("Errore salvataggio config.json: "+err.Error()), http.StatusSeeOther)
			return
		}
		setConfig(updated)
		cfgWriteMu.Unlock()
		if updated.KeepArticles > 0 {
			for _, g := range getSubscriptions() {
				pruneGroupArticles(g.Name, updated.KeepArticles)
			}
			_, _ = db.Exec("PRAGMA wal_checkpoint(PASSIVE)")
		}
		msg := "Configurazione salvata in config.json!"
		if updated.DBPath != old.DBPath || updated.ListenAddr != old.ListenAddr {
			msg += " Riavvia nurigeul per applicare il nuovo percorso database e/o indirizzo di ascolto."
		}
		if !isLoopbackListenAddr(updated.ListenAddr) {
			msg += " Attenzione: l'indirizzo di ascolto non è solo locale e l'interfaccia non ha autenticazione."
		}
		http.Redirect(w, r, "/?config=1&msg_ok="+url.QueryEscape(msg), http.StatusSeeOther)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "Metodo non consentito", http.StatusMethodNotAllowed)
			return
		}
		cfgSnap := getConfig()
		groups := getSubscriptions()
		groupParam := r.URL.Query().Get("group")
		viewParam := r.URL.Query().Get("view")
		searchQuery := strings.TrimSpace(r.URL.Query().Get("q"))
		currentGroup := groupParam

		if currentGroup == "" {
			lastGroup := strings.TrimSpace(cfgSnap.LastGroup)
			if lastGroup != "" {
				for _, g := range groups {
					if g.Name == lastGroup {
						currentGroup = g.Name
						break
					}
				}
			}
		}
		if currentGroup == "" && len(groups) > 0 {
			currentGroup = groups[0].Name
		}
		if currentGroup != "" && cfgSnap.LastGroup != currentGroup {
			go func(group string) {
				cfgWriteMu.Lock()
				defer cfgWriteMu.Unlock()
				snap := getConfig()
				if snap.LastGroup == group {
					return
				}
				snap.LastGroup = group
				if err := saveConfig(configPath, snap); err != nil {
					log.Printf("[CONFIG] op=last_group group=%s path=%s err=%v", group, configPath, err)
					return
				}
				setConfig(snap)
			}(currentGroup)
		}

		syncStateMu.RLock()
		tStr := lastSyncTime.Format("15:04:05")
		if lastSyncTime.IsZero() {
			tStr = "in corso..."
		}
		syncStateMu.RUnlock()

		mobileView := "threads"
		configMode := r.URL.Query().Get("config") == "1"
		if configMode {
			mobileView = "content"
		} else if viewParam == "groups" || (groupParam == "" && r.URL.Query().Get("msg") == "" && r.URL.Query().Get("compose") == "" && r.URL.Query().Get("reply") == "") {
			mobileView = "groups"
		}

		pageCfg := cfgSnap
		pageCfg.NNTPPass = "" // never render the saved password back
		data := PageData{
			Groups:       groups,
			CurrentGroup: currentGroup,
			DefaultFrom:  cfgSnap.fromHeader(),
			ConfigMode:   configMode,
			Config:       pageCfg,
			KillfileText: strings.Join(cfgSnap.Killfile, "\n"),
			Version:      appVersion,
			CSRFToken:    csrfTokenValue(),
			RepoURL:      appRepoURL,
			SearchQuery:  searchQuery,
			LastSyncTime: tStr,
			MobileView:   mobileView,
			Error:        r.URL.Query().Get("err"),
			Success:      r.URL.Query().Get("msg_ok"),
		}

		if currentGroup != "" {
			if r.URL.Query().Get("compose") == "1" {
				data.ComposeMode = true
				data.MobileView = "content"
			}

			if replyParam := r.URL.Query().Get("reply"); replyParam != "" {
				if num, err := strconv.Atoi(replyParam); err == nil {
					if art, err := getArticle(currentGroup, num); err == nil {
						data.ComposeMode = true
						data.ReplyTo = art
						data.QuotedBody = quoteText(art.Body)
						data.MobileView = "content"
					}
				}
			}

			if msgParam := r.URL.Query().Get("msg"); msgParam != "" {
				if num, err := strconv.Atoi(msgParam); err == nil {
					art, err := getArticle(currentGroup, num)
					if err != nil {
						log.Printf("[ARTICLE] group=%s msg=%s op=read time=%s err=%v", currentGroup, msgParam, time.Now().Format(time.RFC3339), err)
						data.Error = fmt.Sprintf("Errore lettura articolo: %v", err)
					} else {
						data.SelectedArticle = art
						killSnap := append([]string(nil), cfgSnap.Killfile...)
						data.SelectedKilled = isKilledAuthor(art.Author, killSnap)
						data.Groups = getSubscriptions()
						data.MobileView = "content"
					}
				}
			}

			limit := articlePageSize
			if showParam := r.URL.Query().Get("show"); showParam != "" {
				if n, err := strconv.Atoi(showParam); err == nil && n > limit {
					limit = n
				}
			}
			if limit > 10000 {
				limit = 10000
			}
			flat, hasMore := loadArticlePage(currentGroup, searchQuery, limit)
			killfile := append([]string(nil), cfgSnap.Killfile...)
			data.Articles = markRepliesToMine(buildThreadedListWithKillfile(flat, killfile), cfgSnap.fromHeader())
			data.ArticlesLimit = limit
			data.ArticlesHasMore = hasMore
			data.NextArticles = limit + articlePageSize
		}

		if err := tmpl.Execute(w, data); err != nil {
			log.Printf("[HTTP] Errore rendering template: %v", err)
		}
	})

	startCfg := getConfig()
	if err := validateListenAddr(startCfg.ListenAddr); err != nil {
		fatalExit("Configurazione non valida: %v", err)
	}
	if !isLoopbackListenAddr(startCfg.ListenAddr) {
		log.Printf("ATTENZIONE: nurigeul ascolta su %s, non solo in locale, e l'interfaccia web non ha autenticazione.", startCfg.ListenAddr)
	}
	ln, err := net.Listen("tcp", startCfg.ListenAddr)
	if err != nil {
		fatalExit("Impossibile avviare nurigeul su %s (porta già in uso?): %v", startCfg.ListenAddr, err)
	}

	srv := &http.Server{
		Handler:           securityHeaders(csrfProtect(mux)),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		<-sigCh
		log.Println("Spegnimento di nurigeul in corso...")
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		srv.Shutdown(shutdownCtx)
	}()

	targetURL := browserURLFromAddr(startCfg.ListenAddr)
	fmt.Printf("nurigeul (누리글) v%s avviato su %s (server NNTP: %s)\n", appVersion, targetURL, startCfg.NNTPServer)

	if startCfg.OpenBrowser {
		go func() {
			time.Sleep(300 * time.Millisecond)
			openSystemBrowser(targetURL)
		}()
	}

	if err := srv.Serve(ln); err != http.ErrServerClosed {
		fatalExit("Errore critico server HTTP: %v", err)
	}
}
