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
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateGroupName(t *testing.T) {
	for _, ok := range []string{"misc.test", "php.general", "comp.lang.go", "alt.test-1_2+3", "control"} {
		if err := validateGroupName(ok); err != nil {
			t.Fatalf("validateGroupName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "misc test", "misc.test\r\nPOST", "misc.test\nQUIT", ".misc.test", "misc.test.", "misc..test", "misc/test", "misc\ttest"} {
		if err := validateGroupName(bad); err == nil {
			t.Fatalf("validateGroupName(%q) = nil, want error", bad)
		}
	}
}

func TestValidateCredentials(t *testing.T) {
	if err := validateNNTPUsername("alice"); err != nil {
		t.Fatalf("username alice: %v", err)
	}
	for _, bad := range []string{"al ice", "alice\r\nPOST", "alice\t"} {
		if err := validateNNTPUsername(bad); err == nil {
			t.Fatalf("validateNNTPUsername(%q) = nil, want error", bad)
		}
	}
	if err := validateNNTPPassword("correct horse battery"); err != nil {
		t.Fatalf("password with spaces should be allowed: %v", err)
	}
	if err := validateNNTPPassword("secret\r\nPOST"); err == nil {
		t.Fatal("password with CRLF accepted, want error")
	}
}

func TestCSRFProtect(t *testing.T) {
	handler := csrfProtect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	token := csrfTokenValue()

	post := func(body, origin string) int {
		req := httptest.NewRequest(http.MethodPost, "/post", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Host = "127.0.0.1:8080"
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := post("group=misc.test", ""); code != http.StatusForbidden {
		t.Fatalf("POST without token = %d, want 403", code)
	}
	if code := post("csrf_token=wrong", ""); code != http.StatusForbidden {
		t.Fatalf("POST with wrong token = %d, want 403", code)
	}
	// A valid token is proof enough: embedded browsers/webviews send
	// Origin: null or a mismatched Origin even for our own forms.
	if code := post("csrf_token="+token, "http://evil.example"); code != http.StatusOK {
		t.Fatalf("POST with valid token but mismatched Origin = %d, want 200", code)
	}
	if code := post("csrf_token="+token, "null"); code != http.StatusOK {
		t.Fatalf("POST with valid token and Origin null = %d, want 200", code)
	}
	if code := post("csrf_token="+token, "http://127.0.0.1:8080"); code != http.StatusOK {
		t.Fatalf("POST with token and same Origin = %d, want 200", code)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d, want 200", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	handler := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-store",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Fatalf("%s = %q, want %q", header, got, want)
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("CSP = %q, want frame-ancestors 'none'", csp)
	}
}

// fakeNNTP starts a scripted NNTP server on loopback and returns a client
// connection to it. The script receives the server side of the socket.
func fakeNNTP(t *testing.T, script func(net.Conn)) *textproto.Conn {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		script(conn)
	}()
	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return textproto.NewConn(raw)
}

func readCmd(t *testing.T, r *bufio.Reader) string {
	line, err := r.ReadString('\n')
	if err != nil {
		return ""
	}
	return strings.TrimRight(line, "\r\n")
}

func TestAuthenticateNNTP281Shortcut(t *testing.T) {
	conn := fakeNNTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		_ = readCmd(t, r) // AUTHINFO USER
		_, _ = c.Write([]byte("281 Welcome\r\n"))
	})
	if err := authenticateNNTP(conn, "alice", "secret"); err != nil {
		t.Fatalf("authenticateNNTP with 281 shortcut: %v", err)
	}
}

func TestAuthenticateNNTP381Flow(t *testing.T) {
	conn := fakeNNTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		_ = readCmd(t, r)
		_, _ = c.Write([]byte("381 Password required\r\n"))
		_ = readCmd(t, r)
		_, _ = c.Write([]byte("281 Welcome\r\n"))
	})
	if err := authenticateNNTP(conn, "alice", "secret"); err != nil {
		t.Fatalf("authenticateNNTP with 381 flow: %v", err)
	}
}

func TestAuthenticateNNTPRejected(t *testing.T) {
	conn := fakeNNTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		_ = readCmd(t, r)
		_, _ = c.Write([]byte("481 Authentication failed\r\n"))
	})
	if err := authenticateNNTP(conn, "alice", "wrong"); err == nil {
		t.Fatal("authenticateNNTP accepted a 481, want error")
	}
}

func TestFetchOverviewFallsBackToXOver(t *testing.T) {
	conn := fakeNNTP(t, func(c net.Conn) {
		r := bufio.NewReader(c)
		_ = readCmd(t, r) // OVER
		_, _ = c.Write([]byte("500 Unknown command\r\n"))
		_ = readCmd(t, r) // XOVER
		_, _ = c.Write([]byte("224 Overview follows\r\n1\tSubject\tAlice\tdate\t<1@test>\t\t10\t1\r\n.\r\n"))
	})
	lines, err := fetchOverview(conn, nil, 1, 1)
	if err != nil {
		t.Fatalf("fetchOverview: %v", err)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "Subject") {
		t.Fatalf("lines = %v", lines)
	}
}

func TestReadDotLinesLimited(t *testing.T) {
	conn := fakeNNTP(t, func(c net.Conn) {
		_, _ = c.Write([]byte("hello\r\n..dot line\r\n.\r\n"))
	})
	lines, err := readDotLinesLimited(conn, 1024)
	if err != nil {
		t.Fatalf("readDotLinesLimited: %v", err)
	}
	if len(lines) != 2 || lines[0] != "hello" || lines[1] != ".dot line" {
		t.Fatalf("lines = %q", lines)
	}

	big := fakeNNTP(t, func(c net.Conn) {
		_, _ = c.Write([]byte(strings.Repeat("a", 500) + "\r\n.\r\n"))
	})
	if _, err := readDotLinesLimited(big, 100); err == nil {
		t.Fatal("readDotLinesLimited accepted an oversized response, want error")
	}
}

func TestEscapeLikeAndDSN(t *testing.T) {
	if got := escapeLike(`100%_x\y`); got != `100\%\_x\\y` {
		t.Fatalf("escapeLike = %q", got)
	}
	if dsn := sqliteDSN("nurigeul.db"); !strings.HasPrefix(dsn, "nurigeul.db?_pragma=") {
		t.Fatalf("sqliteDSN plain = %q", dsn)
	}
	if dsn := sqliteDSN("weird?name.db"); !strings.Contains(dsn, "%3F") || strings.Contains(dsn, "weird?name") {
		t.Fatalf("sqliteDSN with ? = %q, want escaped file URI", dsn)
	}
}

func TestListenAddrValidation(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:8080", "localhost:8080", "0.0.0.0:8080", "[::1]:8080"} {
		if err := validateListenAddr(ok); err != nil {
			t.Fatalf("validateListenAddr(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "8080", "127.0.0.1:0", "127.0.0.1:99999", "127.0.0.1:http"} {
		if err := validateListenAddr(bad); err == nil {
			t.Fatalf("validateListenAddr(%q) = nil, want error", bad)
		}
	}
	if !isLoopbackListenAddr("127.0.0.1:8080") || !isLoopbackListenAddr("[::1]:8080") {
		t.Fatal("loopback addresses not recognised")
	}
	if isLoopbackListenAddr("0.0.0.0:8080") {
		t.Fatal("0.0.0.0 reported as loopback")
	}
}

func TestGetArticleUsesCacheWithoutUserAgent(t *testing.T) {
	origCfg := getConfig()
	origDB := db
	defer func() {
		if db != nil && db != origDB {
			_ = db.Close()
		}
		db = origDB
		setConfig(origCfg)
	}()

	tmp := t.TempDir()
	setConfig(Config{
		NNTPServer: "news.invalid:119",
		DBPath:     filepath.Join(tmp, "test.db"),
		ListenAddr: "127.0.0.1:8080",
	})
	initDB()
	_, err := db.Exec(`INSERT INTO articles (group_name, number, message_id, references_hdr, subject, author, date, body, user_agent, read)
		VALUES ('misc.test', 1, '<1@test>', '', 'Cached', 'Alice <a@test>', '', 'corpo in cache', '', 0)`)
	if err != nil {
		t.Fatalf("insert cached article: %v", err)
	}
	art, err := getArticle("misc.test", 1)
	if err != nil {
		t.Fatalf("getArticle from cache: %v", err)
	}
	if art.Body != "corpo in cache" || !art.Read {
		t.Fatalf("article = %+v", art)
	}
}
