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
	"database/sql"
	"log"
	_ "modernc.org/sqlite"
	"sort"
	"strings"
)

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
		db.Exec("INSERT INTO subscriptions (group_name) VALUES ('it.test')")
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

func getSyncResults() []SyncResult {
	syncStateMu.RLock()
	defer syncStateMu.RUnlock()
	return append([]SyncResult(nil), lastSyncResults...)
}

// countUnreadReplies counts unread articles whose References point at
// one of the user's own messages.
func countUnreadReplies() int {
	defaultFrom := getConfig().fromHeader()
	if defaultFrom == "" {
		return 0
	}
	rows, err := db.Query(`SELECT COALESCE(message_id,''), author FROM articles WHERE COALESCE(message_id,'') <> ''`)
	if err != nil {
		return 0
	}
	mine := map[string]bool{}
	for rows.Next() {
		var id, author string
		if rows.Scan(&id, &author) == nil && isMineAuthor(author, defaultFrom) {
			mine[normalizeMsgID(id)] = true
		}
	}
	rows.Close()
	if len(mine) == 0 {
		return 0
	}
	rows, err = db.Query(`SELECT COALESCE(references_hdr,''), author FROM articles WHERE read = 0`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	killfile := getConfig().Killfile
	n := 0
	for rows.Next() {
		var refs, author string
		if rows.Scan(&refs, &author) != nil || isMineAuthor(author, defaultFrom) || isKilledAuthor(author, killfile) {
			continue
		}
		for _, ref := range strings.Fields(refs) {
			if mine[normalizeMsgID(ref)] {
				n++
				break
			}
		}
	}
	return n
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
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func loadArticlePage(group, searchQuery string, limit int, unreadOnly bool, keepNumber int) ([]Article, bool) {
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
				WHERE a.group_name = ? AND articles_fts MATCH ? AND (? = 0 OR a.read = 0 OR a.number = ?)
				ORDER BY a.number DESC LIMIT ?`,
				group, match, boolToInt(unreadOnly), keepNumber, limit+1)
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
				WHERE group_name = ? AND (? = 0 OR read = 0 OR number = ?) AND (subject LIKE ? ESCAPE '\' OR author LIKE ? ESCAPE '\' OR COALESCE(body,'') LIKE ? ESCAPE '\')
				ORDER BY number DESC LIMIT ?`,
				group, boolToInt(unreadOnly), keepNumber, like, like, like, limit+1)
		} else {
			rows, err = db.Query(`
				SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
				FROM articles
				WHERE group_name = ? AND (? = 0 OR read = 0 OR number = ?) AND (subject LIKE ? ESCAPE '\' OR author LIKE ? ESCAPE '\')
				ORDER BY number DESC LIMIT ?`,
				group, boolToInt(unreadOnly), keepNumber, like, like, limit+1)
		}
	} else if rows == nil {
		rows, err = db.Query(`
			SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
			FROM articles WHERE group_name = ? AND (? = 0 OR read = 0 OR number = ?)
			ORDER BY number DESC LIMIT ?`, group, boolToInt(unreadOnly), keepNumber, limit+1)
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
