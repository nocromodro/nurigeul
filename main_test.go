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
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSanitizeHeaderValue(t *testing.T) {
	in := "  Oggetto\r\nIniettato: male  "
	got := sanitizeHeaderValue(in)
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("expected CR/LF stripped, got %q", got)
	}
	if got != "Oggetto  Iniettato: male" {
		t.Fatalf("unexpected sanitized value: %q", got)
	}
}

func TestBuildThreadedList(t *testing.T) {
	flat := []Article{
		{Number: 1, MessageID: "<1@test>", Subject: "Root"},
		{Number: 2, MessageID: "<2@test>", References: "<1@test>", Subject: "Re: Root"},
		{Number: 3, MessageID: "<3@test>", References: "<1@test> <2@test>", Subject: "Re: Root 2"},
	}
	res := buildThreadedList(flat)
	if len(res) != 3 {
		t.Fatalf("expected 3 articles, got %d", len(res))
	}
	if res[0].Number != 1 || res[0].Depth != 0 {
		t.Fatalf("unexpected root: %+v", res[0])
	}
	if res[1].Number != 2 || res[1].Depth != 1 {
		t.Fatalf("unexpected first reply: %+v", res[1])
	}
	if res[2].Number != 3 || res[2].Depth != 2 {
		t.Fatalf("unexpected nested reply: %+v", res[2])
	}
}

func TestExtractReadableBodyMultipart(t *testing.T) {
	raw := "Content-Type: multipart/alternative; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nCiao mondo\r\n" +
		"--b1\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<b>Ciao mondo</b>\r\n" +
		"--b1--\r\n"
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadMessage failed: %v", err)
	}
	body := extractReadableBody(msg)
	if !strings.Contains(body, "Ciao mondo") || strings.Contains(body, "<b>") {
		t.Fatalf("unexpected extracted body: %q", body)
	}
}

func TestFormatFromHeader(t *testing.T) {
	got := formatFromHeader("Giulia Rossi <giulia@example.com>")
	if got != "Giulia Rossi <giulia@example.com>" {
		t.Fatalf("unexpected ASCII From: %q", got)
	}
	gotUTF8 := formatFromHeader("Björn Østergaard <bjorn@example.org>")
	if !strings.Contains(gotUTF8, "<bjorn@example.org>") || !strings.Contains(gotUTF8, "=?utf-8?") {
		t.Fatalf("expected Q-encoded display name, got: %q", gotUTF8)
	}
}

func TestBuildThreadedListOrder(t *testing.T) {
	input := []Article{
		{Number: 1, MessageID: "<r1@example.com>", Subject: "Root"},
		{Number: 2, MessageID: "<c1@example.com>", References: "<r1@example.com>", Subject: "Re: Root"},
		{Number: 3, MessageID: "<r2@example.com>", Subject: "Other"},
	}
	got := buildThreadedList(input)
	if len(got) != 3 {
		t.Fatalf("expected 3 articles, got %d", len(got))
	}
	if got[0].Number != 3 || got[0].Depth != 0 || got[1].Number != 1 || got[1].Depth != 0 || got[2].Number != 2 || got[2].Depth != 1 {
		t.Fatalf("unexpected threaded order: %+v", got)
	}
}

func TestNormalizeNNTPAddr(t *testing.T) {
	if got := normalizeNNTPAddr("news.nurigeul.invalid:119", true); got != "news.nurigeul.invalid:563" {
		t.Fatalf("expected :563, got %q", got)
	}
	if got := normalizeNNTPAddr("news.nurigeul.invalid:563", false); got != "news.nurigeul.invalid:119" {
		t.Fatalf("expected :119, got %q", got)
	}
	if got := normalizeNNTPAddr("news.nurigeul.invalid", true); got != "news.nurigeul.invalid:563" {
		t.Fatalf("expected default :563, got %q", got)
	}
}

func TestIsMineAuthor(t *testing.T) {
	defaultFrom := "Mario Rossi <mario@example.com>"
	if !isMineAuthor("Mario Rossi <mario@example.com>", defaultFrom) {
		t.Fatal("expected exact match to return true")
	}
	if !isMineAuthor("M. Rossi <MARIO@EXAMPLE.COM>", defaultFrom) {
		t.Fatal("expected case-insensitive email match to return true")
	}
	if isMineAuthor("Luigi Bianchi <luigi@example.com>", defaultFrom) {
		t.Fatal("expected different author to return false")
	}
}

func TestIsKilledAuthor(t *testing.T) {
	kill := []string{"troll@example.com", "Spammer", "mario"}
	if !isKilledAuthor("Bad Guy <TROLL@example.com>", kill) {
		t.Fatal("expected exact email match in killfile")
	}
	if isKilledAuthor("Other <not-troll@example.com>", kill) {
		t.Fatal("expected substring inside email NOT to match")
	}
	if !isKilledAuthor("Super Spammer <spam@example.org>", kill) {
		t.Fatal("expected display name substring match in killfile")
	}
	if isKilledAuthor("Utente Normale <mario@example.com>", kill) {
		t.Fatal("expected name-only entry NOT to match inside email address")
	}
	if isKilledAuthor("Utente Normale <ok@example.com>", kill) {
		t.Fatal("expected normal user not to be killed")
	}
}

func TestParseKillfileText(t *testing.T) {
	raw := "troll@example.com\n\n  TROLL@example.com \nNome Utente\n"
	got := parseKillfileText(raw)
	if len(got) != 2 {
		t.Fatalf("expected 2 deduplicated entries, got %d: %v", len(got), got)
	}
	if got[0] != "troll@example.com" || got[1] != "Nome Utente" {
		t.Fatalf("unexpected entries: %v", got)
	}
}

func TestSaveConfigAtomicAndKillfilePersistence(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.json")
	cfgMu.RLock()
	origCfg := cfg
	cfgMu.RUnlock()
	defer func() {
		setConfig(origCfg)
	}()
	setConfig(Config{
		NNTPServer:      "news.example.org:119",
		DefaultFrom:     "Me <me@example.com>",
		DBPath:          filepath.Join(tmpDir, "nurigeul.db"),
		ListenAddr:      "127.0.0.1:8080",
		SyncIntervalSec: 60,
		MaxArticles:     50,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/kill", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		author := strings.TrimSpace(r.FormValue("author"))
		entry := extractEmailAddr(author)
		if entry == "" {
			entry = author
		}
		cfgWriteMu.Lock()
		cfgMu.RLock()
		updated := cfg
		cfgMu.RUnlock()
		exists := false
		for _, k := range updated.Killfile {
			if strings.EqualFold(strings.TrimSpace(k), entry) {
				exists = true
				break
			}
		}
		if !exists {
			updated.Killfile = append(append([]string(nil), updated.Killfile...), entry)
			if err := saveConfig(cfgPath, updated); err != nil {
				cfgWriteMu.Unlock()
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			setConfig(updated)
		}
		cfgWriteMu.Unlock()
		_ = group
		w.WriteHeader(http.StatusSeeOther)
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			form := "group=comp.test&author=" + "Troll+User+%3Ctroll%40example.com%3E"
			req := httptest.NewRequest(http.MethodPost, "/kill", strings.NewReader(form))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusSeeOther {
				t.Errorf("expected 303, got %d", rec.Code)
			}
		}()
	}
	wg.Wait()

	cfgMu.RLock()
	kill := append([]string(nil), cfg.Killfile...)
	cfgMu.RUnlock()
	if len(kill) != 1 || kill[0] != "troll@example.com" {
		t.Fatalf("expected deduplicated killfile [troll@example.com], got %v", kill)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("expected persisted config.json: %v", err)
	}
}

func TestBuildThreadedListWithKillfilePlaceholder(t *testing.T) {
	flat := []Article{
		{Number: 1, MessageID: "<1@test>", Subject: "Root killato", Author: "Troll <troll@example.com>"},
		{Number: 2, MessageID: "<2@test>", References: "<1@test>", Subject: "Re: Root killato", Author: "Utente <ok@example.com>"},
		{Number: 3, MessageID: "<3@test>", Subject: "Solo killato", Author: "Troll <troll@example.com>"},
	}
	res := buildThreadedListWithKillfile(flat, []string{"troll@example.com"})
	if len(res) != 2 {
		t.Fatalf("expected 2 items (1 placeholder + 1 reply), got %d: %+v", len(res), res)
	}
	if !res[0].KilledPlaceholder || res[0].Depth != 0 {
		t.Fatalf("expected first item to be depth-0 placeholder, got %+v", res[0])
	}
	if res[1].Number != 2 || res[1].Depth != 1 {
		t.Fatalf("expected reply to keep depth 1 under placeholder, got %+v", res[1])
	}
}

func TestMarkRepliesToMine(t *testing.T) {
	articles := []Article{
		{Number: 1, MessageID: "<me@test>", Author: "Me <me@example.com>", Subject: "Mio post"},
		{Number: 2, MessageID: "<r1@test>", References: "<me@test>", Author: "Altri <a@example.com>", Subject: "Re: Mio post", Depth: 1},
		{Number: 3, MessageID: "<r2@test>", References: "<me@test> <r1@test>", Author: "Terzi <b@example.com>", Subject: "Re: Re: Mio post", Depth: 2},
	}
	res := markRepliesToMine(articles, "me@example.com")
	if res[0].ReplyToMine {
		t.Fatalf("own post should not be marked as ReplyToMine")
	}
	if !res[1].ReplyToMine {
		t.Fatalf("direct reply to own post should be marked as ReplyToMine")
	}
	if res[2].ReplyToMine {
		t.Fatalf("indirect reply should not be marked as direct ReplyToMine")
	}
}
