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
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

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
