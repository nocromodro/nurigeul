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
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"golang.org/x/text/encoding/htmlindex"
	"html"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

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
	var results []SyncResult
	if len(groups) > 0 {
		nntpMu.Lock()
		conn, rawConn, err := dialNNTP()
		if err != nil {
			log.Printf("[Background Sync] Connessione NNTP fallita: %v", err)
			for _, g := range groups {
				results = append(results, SyncResult{Group: g.Name, Error: err.Error()})
			}
		} else {
			for _, g := range groups {
				if err := syncGroupOnConn(conn, rawConn, g.Name); err != nil {
					log.Printf("[Background Sync] Errore su %s: %v", g.Name, err)
					results = append(results, SyncResult{Group: g.Name, Error: err.Error()})
				} else {
					results = append(results, SyncResult{Group: g.Name, OK: true})
				}
			}
			conn.Cmd("QUIT")
			conn.Close()
		}
		nntpMu.Unlock()
	}
	syncStateMu.Lock()
	lastSyncTime = time.Now()
	lastSyncResults = results
	syncStateMu.Unlock()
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
