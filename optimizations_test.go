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
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func setupTestDB(t *testing.T, cfg Config) {
	t.Helper()
	origCfg := getConfig()
	origDB := db
	t.Cleanup(func() {
		if db != nil && db != origDB {
			_ = db.Close()
		}
		db = origDB
		setConfig(origCfg)
	})
	if cfg.DBPath == "" {
		cfg.DBPath = filepath.Join(t.TempDir(), "test.db")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8080"
	}
	setConfig(cfg)
	initDB()
	if _, err := db.Exec(`DELETE FROM subscriptions`); err != nil {
		t.Fatalf("clear subscriptions: %v", err)
	}
}

func insertArticle(t *testing.T, group string, number int, subject, author string, read int) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO articles (group_name, number, message_id, references_hdr, subject, author, date, body, read)
		VALUES (?, ?, ?, '', ?, ?, '', '', ?)`,
		group, number, fmt.Sprintf("<%d@test>", number), subject, author, read)
	if err != nil {
		t.Fatalf("insert article %s #%d: %v", group, number, err)
	}
}

func TestGetSubscriptionsUnreadCountsWithKillfile(t *testing.T) {
	setupTestDB(t, Config{Killfile: []string{"troll@test"}})
	for _, g := range []string{"misc.test", "alt.test"} {
		if _, err := db.Exec(`INSERT INTO subscriptions (group_name) VALUES (?)`, g); err != nil {
			t.Fatal(err)
		}
	}
	insertArticle(t, "misc.test", 1, "Uno", "Alice <a@test>", 0)
	insertArticle(t, "misc.test", 2, "Due", "Alice <a@test>", 0)
	insertArticle(t, "misc.test", 3, "Tre", "Troll <troll@test>", 0)
	insertArticle(t, "misc.test", 4, "Quattro", "Bob <b@test>", 1)
	insertArticle(t, "alt.test", 1, "Altro", "Alice <a@test>", 0)

	groups := getSubscriptions()
	if len(groups) != 2 {
		t.Fatalf("groups = %+v", groups)
	}
	byName := map[string]int{}
	for _, g := range groups {
		byName[g.Name] = g.UnreadCount
	}
	if byName["misc.test"] != 2 {
		t.Fatalf("misc.test unread = %d, want 2 (killfile excluded)", byName["misc.test"])
	}
	if byName["alt.test"] != 1 {
		t.Fatalf("alt.test unread = %d, want 1", byName["alt.test"])
	}
}

func TestLoadArticlePageLimitsToNewest(t *testing.T) {
	setupTestDB(t, Config{})
	for i := 1; i <= 10; i++ {
		insertArticle(t, "misc.test", i, fmt.Sprintf("Oggetto %d", i), "Alice <a@test>", 0)
	}
	page, hasMore := loadArticlePage("misc.test", "", 3, false, 0)
	if !hasMore {
		t.Fatal("hasMore = false, want true")
	}
	if len(page) != 3 || page[0].Number != 8 || page[2].Number != 10 {
		t.Fatalf("page = %+v, want numbers 8..10 ascending", page)
	}
	page, hasMore = loadArticlePage("misc.test", "", 20, false, 0)
	if hasMore || len(page) != 10 || page[0].Number != 1 {
		t.Fatalf("full page = %d articles hasMore=%v", len(page), hasMore)
	}
	page, hasMore = loadArticlePage("misc.test", "Oggetto 1", 5, false, 0)
	if hasMore || len(page) != 2 {
		t.Fatalf("search page = %+v hasMore=%v, want 2 matches", page, hasMore)
	}
}

func TestSyncAllGroupsUsesSingleConnection(t *testing.T) {
	var connections atomic.Int32
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				_, _ = c.Write([]byte("200 fake NNTP ready\r\n"))
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					cmd := strings.TrimRight(line, "\r\n")
					switch {
					case strings.HasPrefix(cmd, "GROUP "):
						group := strings.TrimPrefix(cmd, "GROUP ")
						_, _ = fmt.Fprintf(c, "211 1 1 1 %s\r\n", group)
					case strings.HasPrefix(cmd, "OVER ") || strings.HasPrefix(cmd, "XOVER "):
						_, _ = c.Write([]byte("224 Overview follows\r\n1\tOggetto\tAlice <a@test>\tMon, 28 Dec 2026 10:00:00 +0100\t<1@test>\t\r\n.\r\n"))
					case cmd == "QUIT":
						_, _ = c.Write([]byte("205 Bye\r\n"))
						return
					default:
						_, _ = c.Write([]byte("500 Unknown\r\n"))
					}
				}
			}(conn)
		}
	}()

	setupTestDB(t, Config{NNTPServer: listener.Addr().String(), MaxArticles: 60})
	for _, g := range []string{"misc.test", "alt.test", "it.test"} {
		if _, err := db.Exec(`INSERT INTO subscriptions (group_name) VALUES (?)`, g); err != nil {
			t.Fatal(err)
		}
	}
	syncAllGroups()
	if got := connections.Load(); got != 1 {
		t.Fatalf("NNTP connections = %d, want exactly 1 for 3 groups", got)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM articles`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("synced articles = %d, want 3 (one per group)", count)
	}
}
