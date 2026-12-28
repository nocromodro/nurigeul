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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadOrCreateCSRFTokenPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".nurigeul-csrf-token")
	first := loadOrCreateCSRFToken(path)
	if len(first) != 64 {
		t.Fatalf("token length = %d, want 64 hex chars", len(first))
	}
	second := loadOrCreateCSRFToken(path)
	if second != first {
		t.Fatalf("token changed across loads: %q then %q", first, second)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file permissions = %o, want 600", perm)
	}
}

func TestLoadOrCreateCSRFTokenRegeneratesInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".nurigeul-csrf-token")
	if err := os.WriteFile(path, []byte("non-un-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := loadOrCreateCSRFToken(path)
	if len(token) != 64 || token == "non-un-token" {
		t.Fatalf("token = %q, want a fresh 64-char hex token", token)
	}
	if again := loadOrCreateCSRFToken(path); again != token {
		t.Fatalf("regenerated token not persisted: %q then %q", token, again)
	}
}

func TestCSRFErrorPageOffersReload(t *testing.T) {
	handler := csrfProtect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", "http://127.0.0.1:8080/?config=1")
	req.Host = "127.0.0.1:8080"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/?config=1&amp;_r=`) || !strings.Contains(body, "Ricarica la pagina") {
		t.Fatalf("error page lacks reload link back to the form:\n%s", body)
	}

	// A foreign Referer must not become the reload target.
	req2 := httptest.NewRequest(http.MethodPost, "/post", strings.NewReader(""))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("Referer", "http://evil.example/phish")
	req2.Host = "127.0.0.1:8080"
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if strings.Contains(rec2.Body.String(), "evil.example") {
		t.Fatalf("error page links to foreign referer:\n%s", rec2.Body.String())
	}
}

func TestCSRFRejectionReason(t *testing.T) {
	token := csrfTokenValue()
	mk := func(body, origin, site string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/post", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		req.Host = "127.0.0.1:8080"
		return req
	}
	if reason := csrfRejectionReason(mk("", "", "")); reason != "token mancante" {
		t.Fatalf("missing token reason = %q", reason)
	}
	if reason := csrfRejectionReason(mk("csrf_token=wrong", "", "")); reason != "token non corrispondente" {
		t.Fatalf("wrong token reason = %q", reason)
	}
	// Embedded browsers/webviews: valid token must win.
	if reason := csrfRejectionReason(mk("csrf_token="+token, "null", "cross-site")); reason != "" {
		t.Fatalf("valid token with Origin null rejected: %q", reason)
	}
	if reason := csrfRejectionReason(mk("csrf_token="+token, "http://192.168.1.10:8080", "same-origin")); reason != "" {
		t.Fatalf("valid token with LAN Origin rejected: %q", reason)
	}
}
