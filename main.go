package main

import (
	"bytes"
	"context"
	"crypto/rand"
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
	appVersion = "0.9.3"
	appRepoURL = "https://github.com/nocromodro/nurigeul.git"
)

func appUserAgent() string {
	return "nurigeul " + appVersion
}

type Config struct {
	NNTPServer      string `json:"nntp_server"`
	UseTLS          bool   `json:"use_tls"`
	NNTPUser        string `json:"nntp_user"`
	NNTPPass        string `json:"nntp_pass"`
	DefaultFrom     string `json:"default_from"`
	Signature       string `json:"signature"`
	DBPath          string `json:"db_path"`
	ListenAddr      string `json:"listen_addr"`
	SyncIntervalSec int    `json:"sync_interval_sec"`
	MaxArticles     int    `json:"max_articles"`
	KeepArticles    int    `json:"keep_articles"`
	OpenBrowser     bool     `json:"open_browser"`
	Killfile        []string `json:"killfile,omitempty"`
	LastGroup       string   `json:"last_group,omitempty"`
}

type GroupInfo struct {
	Name        string `json:"name"`
	UnreadCount int    `json:"unread_count"`
}

type Article struct {
	Number     int
	MessageID  string
	References string
	UserAgent  string
	Subject    string
	Author     string
	Date       string
	Body       string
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
	SelectedArticle *Article
	SelectedKilled  bool
	ComposeMode     bool
	ConfigMode      bool
	Config          Config
	KillfileText    string
	Version         string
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
	cfgSaveMu    sync.Mutex
	cfgWriteMu   sync.Mutex
	cfg          Config
	db           *sql.DB
	nntpMu       sync.Mutex
	syncStateMu  sync.RWMutex
	lastSyncTime time.Time
	decoder      = &mime.WordDecoder{
		CharsetReader: charsetReader,
	}
	reHTMLTags = regexp.MustCompile(`<[^>]*>`)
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
		NNTPServer:      "news.nurigeul.invalid:119",
		UseTLS:          false,
		NNTPUser:        "",
		NNTPPass:        "",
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
	return defaultCfg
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

func quoteText(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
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
	dsn := fmt.Sprintf("%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-8000)&_pragma=busy_timeout(5000)", cfg.DBPath)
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
	_, _ = db.Exec("CREATE INDEX IF NOT EXISTS idx_articles_group_num ON articles(group_name, number DESC)")
	_, _ = db.Exec("CREATE INDEX IF NOT EXISTS idx_articles_group_read ON articles(group_name, read)")

	var count int
	db.QueryRow("SELECT COUNT(*) FROM subscriptions").Scan(&count)
	if count == 0 {
		db.Exec("INSERT INTO subscriptions (group_name) VALUES ('php.general'), ('php.internals')")
	}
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
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var rawConn net.Conn
	var err error

	addr := normalizeNNTPAddr(cfg.NNTPServer, cfg.UseTLS)
	if cfg.UseTLS {
		host, _, splitErr := net.SplitHostPort(addr)
		if splitErr != nil {
			host = addr
		}
		rawConn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: host})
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

	if cfg.NNTPUser != "" {
		id, err := conn.Cmd("AUTHINFO USER %s", cfg.NNTPUser)
		if err != nil {
			conn.Close()
			return nil, nil, err
		}
		conn.StartResponse(id)
		code, msg, err = conn.ReadResponse(381)
		conn.EndResponse(id)
		if err != nil {
			conn.Close()
			return nil, nil, fmt.Errorf("errore AUTHINFO USER [%d]: %s (%v)", code, msg, err)
		}

		id, err = conn.Cmd("AUTHINFO PASS %s", cfg.NNTPPass)
		if err != nil {
			conn.Close()
			return nil, nil, err
		}
		conn.StartResponse(id)
		code, msg, err = conn.ReadResponse(281)
		conn.EndResponse(id)
		if err != nil {
			conn.Close()
			return nil, nil, fmt.Errorf("errore AUTHINFO PASS [%d]: %s (%v)", code, msg, err)
		}
	}

	return conn, rawConn, nil
}

func bumpNNTPDeadline(rawConn net.Conn) {
	if rawConn != nil {
		_ = rawConn.SetDeadline(time.Now().Add(30 * time.Second))
	}
}

func subscribeGroup(group string) error {
	group = strings.TrimSpace(group)
	if group == "" {
		return fmt.Errorf("nome del gruppo non valido")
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
	conn.Cmd("QUIT")
	conn.Close()
	nntpMu.Unlock()

	if err != nil {
		return fmt.Errorf("il gruppo '%s' non esiste sul server (%v)", group, err)
	}

	if _, err = db.Exec("INSERT OR IGNORE INTO subscriptions (group_name) VALUES (?)", group); err != nil {
		return err
	}

	return syncGroup(group)
}

func syncGroup(group string) error {
	nntpMu.Lock()
	defer nntpMu.Unlock()

	conn, rawConn, err := dialNNTP()
	if err != nil {
		return err
	}
	defer conn.Close()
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

	maxArticles := cfg.MaxArticles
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

	id, err = conn.Cmd("XOVER %d-%d", first, serverLast)
	if err != nil {
		return err
	}
	conn.StartResponse(id)
	if _, _, err := conn.ReadResponse(224); err != nil {
		conn.EndResponse(id)
		return err
	}
	bumpNNTPDeadline(rawConn)
	lines, err := conn.ReadDotLines()
	conn.EndResponse(id)
	conn.Cmd("QUIT")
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
	for _, g := range groups {
		if err := syncGroup(g.Name); err != nil {
			log.Printf("[Background Sync] Errore su %s: %v", g.Name, err)
		}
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
	cfgMu.RLock()
	killfile := append([]string(nil), cfg.Killfile...)
	cfgMu.RUnlock()

	rows, err := db.Query(`
		SELECT s.group_name, COALESCE(a.author, ''), a.read
		FROM subscriptions s
		LEFT JOIN articles a ON s.group_name = a.group_name
		ORDER BY s.group_name ASC`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var groups []GroupInfo
	indexByName := make(map[string]int)
	for rows.Next() {
		var name, author string
		var read sql.NullInt64
		if err := rows.Scan(&name, &author, &read); err != nil {
			continue
		}
		idx, ok := indexByName[name]
		if !ok {
			idx = len(groups)
			indexByName[name] = idx
			groups = append(groups, GroupInfo{Name: name})
		}
		if read.Valid && read.Int64 == 0 && !isKilledAuthor(author, killfile) {
			groups[idx].UnreadCount++
		}
	}
	if err := rows.Err(); err != nil {
		log.Printf("[DB] Errore iterazione sottoscrizioni: %v", err)
	}
	return groups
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
	var art Article
	var cachedBody sql.NullString
	err := db.QueryRow(`
		SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), COALESCE(user_agent,''), subject, author, date, body, read 
		FROM articles WHERE group_name = ? AND number = ?`, group, number).
		Scan(&art.Number, &art.MessageID, &art.References, &art.UserAgent, &art.Subject, &art.Author, &art.Date, &cachedBody, &art.Read)
	if err != nil {
		return nil, err
	}

	if cachedBody.Valid && cachedBody.String != "" && art.UserAgent != "" {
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
	lines, err := conn.ReadDotLines()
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
	group = sanitizeHeaderValue(group)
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

	if sig := strings.TrimSpace(cfg.Signature); sig != "" {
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
		.groups-pane { width: 310px; min-width: 240px; max-width: 460px; resize: horizontal; overflow: hidden; background: var(--beos-panel); color: var(--beos-ink); display: flex; flex-direction: column; flex-shrink: 0; border-right: 1px solid var(--beos-border); }
		.groups-header { padding: 11px 14px; font-weight: 700; background: var(--beos-title); color: #ffffff; font-size: 1.0em; letter-spacing: 0.3px; display: flex; align-items: baseline; gap: 6px; border-bottom: 1px solid var(--beos-title-dark); }
		.groups-header span { font-size: 0.8em; font-weight: 500; color: var(--beos-accent); }
		.sync-status { padding: 7px 14px; background: var(--beos-bg); color: var(--beos-muted); font-size: 0.75em; border-top: 1px solid var(--beos-border); }
		.group-list { flex: 1; overflow-y: auto; background: var(--beos-panel); }
		.group-item { display: flex; justify-content: space-between; align-items: center; padding: 11px 14px; color: var(--beos-ink); text-decoration: none; font-size: 0.9em; border-bottom: 1px solid #c6c6c6; min-height: 42px; }
		.group-item:hover { background: var(--beos-light); }
		.group-item.active { background: var(--beos-title); color: #ffffff; font-weight: 600; }
		.badge { background: var(--beos-bg); color: var(--beos-ink); border: 1px solid var(--beos-border); padding: 1px 7px; border-radius: 3px; font-size: 0.78em; }
		.group-item.active .badge { background: var(--beos-accent); color: var(--beos-accent-ink); border-color: var(--beos-title-dark); font-weight: 700; }
		.sub-form { padding: 11px; background: var(--beos-bg); border-top: 1px solid var(--beos-border); }
		.sub-form input { width: 100%; padding: 8px 10px; border-radius: 2px; border: 1px solid var(--beos-border); background: var(--beos-surface); color: var(--beos-ink); font-size: 16px; margin-bottom: 8px; }
		.sub-form button { width: 100%; padding: 8px; background: var(--beos-accent); color: var(--beos-accent-ink); border: 1px solid #7a6200; border-radius: 2px; cursor: pointer; font-size: 0.88em; font-weight: 700; min-height: 38px; }
		.sub-form button:hover { background: #ffd633; }

		.threads-pane { width: 35%; border-right: 1px solid var(--beos-border); overflow-y: auto; background: var(--beos-panel); flex-shrink: 0; }
		header { padding: 10px 14px; background: var(--beos-title); color: #ffffff; display: flex; justify-content: space-between; align-items: center; gap: 8px; position: sticky; top: 0; z-index: 10; min-height: 50px; border-bottom: 1px solid var(--beos-title-dark); }
		.header-title { display: flex; align-items: center; gap: 8px; overflow: hidden; }
		.header-title strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
		.actions { display: flex; gap: 6px; flex-shrink: 0; align-items: center; }
		.btn { background: var(--beos-panel); color: var(--beos-ink); border: 1px solid #1b3652; padding: 5px 10px; border-radius: 2px; text-decoration: none; font-size: 0.82em; font-weight: 600; cursor: pointer; display: inline-flex; align-items: center; justify-content: center; white-space: nowrap; min-height: 30px; box-shadow: inset 1px 1px 0 var(--beos-light); }
		.btn:hover { background: var(--beos-light); }
		.btn-danger { background: var(--beos-danger); color: #ffffff; border-color: #7a150e; box-shadow: none; }
		.btn-danger:hover { background: #991b1b; }
		.btn-primary { background: var(--beos-accent); color: var(--beos-accent-ink); border-color: #7a6200; font-weight: 700; padding: 8px 14px; }
		.btn-primary:hover { background: #ffd633; }
		.mobile-back { display: none; }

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
		.subject, .subj { font-weight: 700; margin-bottom: 3px; color: #000000; font-size: 0.93em; }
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

		.content-pane { flex: 1; padding: 22px; overflow-y: auto; background: var(--beos-surface); }
		.msg-header { border-bottom: 1px solid var(--beos-border); padding-bottom: 14px; margin-bottom: 18px; display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
		.actions-row { display: flex; flex-wrap: nowrap; align-items: center; gap: 6px; flex-shrink: 0; }
		.actions-row .btn { padding: 4px 8px; font-size: 0.78em; white-space: nowrap; }
		.btn-kill { background: #2c2c2c; color: #f5f5f5; border-color: #111111; font-size: 0.9em; line-height: 1; }
		.btn-kill:hover:not(:disabled) { background: #8f1d1d; border-color: #5c1010; color: #ffffff; }
		.btn-kill.killed, .btn-kill:disabled { background: #5c1010; border-color: #3d0909; color: #f3c6c6; opacity: 0.75; cursor: default; }
		.msg-header h2 { margin: 0 0 8px 0; font-size: 1.22em; color: var(--beos-title-dark); }
		pre { white-space: pre-wrap; word-wrap: break-word; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.91em; line-height: 1.55; color: var(--beos-ink); }
		.alert { padding: 11px 14px; font-size: 0.9em; margin-bottom: 14px; border-radius: 2px; border: 1px solid var(--beos-border); }
		.error { background: #fde8e8; color: var(--beos-danger); border-color: #d98282; }
		.success { background: #eef6e8; color: #245318; border-color: #88b077; }
		.form-group { margin-bottom: 14px; }
		label { display: block; font-weight: 600; margin-bottom: 5px; font-size: 0.9em; color: var(--beos-ink); }
		input[type="text"], textarea { width: 100%; padding: 9px 11px; border: 1px solid var(--beos-border); border-radius: 2px; font-family: inherit; font-size: 16px; background: var(--beos-surface); color: var(--beos-ink); }
		textarea { font-family: ui-monospace, monospace; height: 240px; resize: vertical; }

		@media (max-width: 768px) {
			.groups-pane, .threads-pane, .content-pane {
				display: none;
				width: 100%;
				height: 100vh;
				border-right: none;
			}
			body.view-groups .groups-pane { display: flex; }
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
		<div class="groups-header" style="display:flex;justify-content:space-between;align-items:center;"><span>nurigeul <span>누리글</span> <span style="font-size:0.72em;opacity:0.85;font-weight:400;margin-left:4px;">v{{.Version}}</span></span><div style="display:flex;align-items:center;gap:10px;"><a href="{{.RepoURL}}" target="_blank" rel="noopener noreferrer" title="About / GitHub" style="color:#ffffff;text-decoration:none;font-size:12px;font-weight:600;">About</a><a href="/?config=1" title="Configurazione" style="color:#ffcc00;text-decoration:none;font-size:16px;font-weight:700;">⚙</a></div></div>
		<div class="group-list" id="group-list">
			{{range .Groups}}
			<a class="group-item {{if eq .Name $.CurrentGroup}}active{{end}}" href="/?group={{.Name}}" data-group="{{.Name}}">
				<span>{{.Name}}</span>
				<span class="badge" style="{{if eq .UnreadCount 0}}display:none;{{end}}">{{.UnreadCount}}</span>
			</a>
			{{end}}
		</div>
		<div class="sync-status" id="sync-status">Ultimo sync: {{.LastSyncTime}}</div>
		<form class="sub-form" method="POST" action="/subscribe">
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
				<a class="btn" href="/?group={{.CurrentGroup}}&compose=1">+ Nuovo</a>
				<form method="POST" action="/mark-read" style="display:inline;margin:0;">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn" title="Segna tutti come letti">✓ Letti</button>
				</form>
				<form method="POST" action="/mark-unread" style="display:inline;margin:0;">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn" title="Segna tutti come non letti">↺ Non letti</button>
				</form>
				<button type="button" class="btn" id="collapse-all-threads" title="Collassa tutti i thread">▸ Tutti</button>
				<button type="button" class="btn" id="expand-all-threads" title="Espandi tutti i thread">▾ Tutti</button>
				<a class="btn" href="/?group={{.CurrentGroup}}&sync=1" title="Sincronizza ora">↻</a>
				<form method="POST" action="/unsubscribe" style="display:inline;margin:0;" onsubmit="return confirm('Disiscriversi da {{.CurrentGroup}} ed eliminare i messaggi locali?');">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn btn-danger" title="Disiscriviti">✕</button>
				</form>
			</div>
		</header>
		{{if .CurrentGroup}}
		<form class="search-bar" method="GET" action="/">
			<input type="hidden" name="group" value="{{.CurrentGroup}}">
			<input type="text" name="q" value="{{.SearchQuery}}" placeholder="Cerca oggetto, autore o testo...">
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
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Server NNTP (host:porta)
					<input type="text" id="nntp-server-input" name="nntp_server" value="{{.Config.NNTPServer}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" id="use-tls-checkbox" name="use_tls" value="1" {{if .Config.UseTLS}}checked{{end}}>
					Usa TLS
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Utente NNTP (opzionale)
					<input type="text" name="nntp_user" value="{{.Config.NNTPUser}}" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Password NNTP (opzionale)
					<input type="password" name="nntp_pass" value="{{.Config.NNTPPass}}" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Mittente predefinito (From)
					<input type="text" name="default_from" value="{{.Config.DefaultFrom}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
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
			<form method="POST" action="/post">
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
						<input type="hidden" name="group" value="{{.CurrentGroup}}">
						<input type="hidden" name="author" value="{{.SelectedArticle.Author}}">
						{{if .SelectedKilled}}
						<button type="submit" class="btn btn-kill killed" disabled title="Utente già nel killfile">☠ Già nascosto</button>
						{{else}}
						<button type="submit" class="btn btn-kill" title="Nascondi utente (killfile)">☠</button>
						{{end}}
					</form>
					<a class="btn btn-primary" href="/?group={{.CurrentGroup}}&reply={{.SelectedArticle.Number}}">Rispondi</a>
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
			<pre>{{.SelectedArticle.Body}}</pre>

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
  var pane = document.querySelector('.groups-pane');
  if (!pane) return;
  var key = 'nurigeul_groups_pane_w';
  function isDesktop() { return window.matchMedia('(min-width: 901px)').matches; }
  if (isDesktop()) {
    var saved = parseInt(localStorage.getItem(key) || '', 10);
    if (!isNaN(saved) && saved >= 240 && saved <= 460) {
      pane.style.width = saved + 'px';
    }
  }
  if (typeof ResizeObserver !== 'undefined') {
    var ro = new ResizeObserver(function() {
      if (!isDesktop()) { pane.style.width = ''; return; }
      var w = Math.round(pane.getBoundingClientRect().width);
      if (w >= 240 && w <= 460) localStorage.setItem(key, String(w));
    });
    ro.observe(pane);
  }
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

	funcMap := template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"hasPrefix": strings.HasPrefix,
		"indent": func(depth int) int {
			return 15 + (depth * 18)
		},
		"isMine": isMineAuthor,
	}
	tmpl := template.Must(template.New("index").Funcs(funcMap).Parse(htmlTemplate))

	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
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
		updated := Config{
			NNTPServer:      strings.TrimSpace(r.FormValue("nntp_server")),
			UseTLS:          r.FormValue("use_tls") == "1",
			NNTPUser:        strings.TrimSpace(r.FormValue("nntp_user")),
			NNTPPass:        r.FormValue("nntp_pass"),
			DefaultFrom:     strings.TrimSpace(r.FormValue("default_from")),
			Signature:       r.FormValue("signature"),
			DBPath:          strings.TrimSpace(r.FormValue("db_path")),
			ListenAddr:      strings.TrimSpace(r.FormValue("listen_addr")),
			SyncIntervalSec: interval,
			MaxArticles:     maxArticles,
			KeepArticles:    keepArticles,
			OpenBrowser:     r.FormValue("open_browser") == "1",
			Killfile:        parseKillfileText(r.FormValue("killfile")),
		}
		if updated.NNTPServer == "" || updated.DefaultFrom == "" || updated.DBPath == "" || updated.ListenAddr == "" {
			http.Redirect(w, r, "/?config=1&err="+url.QueryEscape("Server, Mittente, DB e Indirizzo ascolto sono obbligatori"), http.StatusSeeOther)
			return
		}
		cfgWriteMu.Lock()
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
		http.Redirect(w, r, "/?config=1&msg_ok="+url.QueryEscape("Configurazione salvata in config.json!"), http.StatusSeeOther)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		groups := getSubscriptions()
		groupParam := r.URL.Query().Get("group")
		viewParam := r.URL.Query().Get("view")
		searchQuery := strings.TrimSpace(r.URL.Query().Get("q"))
		currentGroup := groupParam

		if currentGroup == "" {
			cfgMu.Lock()
			lastGroup := strings.TrimSpace(cfg.LastGroup)
			cfgMu.Unlock()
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
		if currentGroup != "" {
			cfgMu.Lock()
			changed := cfg.LastGroup != currentGroup
			if changed {
				cfg.LastGroup = currentGroup
			}
			cfgMu.Unlock()
			if changed {
				go func(group string) {
					cfgSaveMu.Lock()
					defer cfgSaveMu.Unlock()
					cfgMu.RLock()
					snap := cfg
					cfgMu.RUnlock()
					snap.LastGroup = group
					if err := saveConfig(configPath, snap); err != nil {
						log.Printf("[CONFIG] op=last_group group=%s path=%s err=%v", group, configPath, err)
					}
				}(currentGroup)
			}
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

		data := PageData{
			Groups:       groups,
			CurrentGroup: currentGroup,
			DefaultFrom:  cfg.DefaultFrom,
			ConfigMode:   configMode,
			Config:       cfg,
			KillfileText: strings.Join(cfg.Killfile, "\n"),
			Version:      appVersion,
			RepoURL:      appRepoURL,
			SearchQuery:  searchQuery,
			LastSyncTime: tStr,
			MobileView:   mobileView,
			Error:        r.URL.Query().Get("err"),
			Success:      r.URL.Query().Get("msg_ok"),
		}

		if currentGroup != "" {
			if r.URL.Query().Get("sync") == "1" {
				if err := syncGroup(currentGroup); err != nil {
					log.Printf("[SYNC] group=%s op=manual_refresh time=%s err=%v", currentGroup, time.Now().Format(time.RFC3339), err)
					data.Error = fmt.Sprintf("Errore aggiornamento: %v", err)
				} else {
					syncStateMu.Lock()
					lastSyncTime = time.Now()
					syncStateMu.Unlock()
					data.LastSyncTime = lastSyncTime.Format("15:04:05")
				}
			}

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
						cfgMu.RLock()
						killSnap := append([]string(nil), cfg.Killfile...)
						cfgMu.RUnlock()
						data.SelectedKilled = isKilledAuthor(art.Author, killSnap)
						data.Groups = getSubscriptions()
						data.MobileView = "content"
					}
				}
			}

			var rows *sql.Rows
			var err error
			if searchQuery != "" {
				like := "%" + searchQuery + "%"
				if len([]rune(searchQuery)) >= 3 {
					rows, err = db.Query(`
						SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
						FROM articles
						WHERE group_name = ? AND (subject LIKE ? OR author LIKE ? OR COALESCE(body,'') LIKE ?)`,
						currentGroup, like, like, like)
				} else {
					rows, err = db.Query(`
						SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read
						FROM articles
						WHERE group_name = ? AND (subject LIKE ? OR author LIKE ?)`,
						currentGroup, like, like)
				}
			} else {
				rows, err = db.Query(`
					SELECT number, COALESCE(message_id,''), COALESCE(references_hdr,''), subject, author, date, read 
					FROM articles WHERE group_name = ?`, currentGroup)
			}
			if err == nil {
				cfgMu.RLock()
				killfile := append([]string(nil), cfg.Killfile...)
				cfgMu.RUnlock()
				var flat []Article
				for rows.Next() {
					var a Article
					if err := rows.Scan(&a.Number, &a.MessageID, &a.References, &a.Subject, &a.Author, &a.Date, &a.Read); err == nil {
						flat = append(flat, a)
					}
				}
				if err := rows.Err(); err != nil {
					log.Printf("[DB] Errore iterazione articoli %s: %v", currentGroup, err)
				}
				rows.Close()
				data.Articles = markRepliesToMine(buildThreadedListWithKillfile(flat, killfile), cfg.DefaultFrom)
			}
		}

		if err := tmpl.Execute(w, data); err != nil {
			log.Printf("[HTTP] Errore rendering template: %v", err)
		}
	})

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		fatalExit("Impossibile avviare nurigeul su %s (porta già in uso?): %v", cfg.ListenAddr, err)
	}

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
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

	targetURL := browserURLFromAddr(cfg.ListenAddr)
	fmt.Printf("nurigeul (누리글) v%s avviato su %s (server NNTP: %s)\n", appVersion, targetURL, cfg.NNTPServer)

	if cfg.OpenBrowser {
		go func() {
			time.Sleep(300 * time.Millisecond)
			openSystemBrowser(targetURL)
		}()
	}

	if err := srv.Serve(ln); err != http.ErrServerClosed {
		fatalExit("Errore critico server HTTP: %v", err)
	}
}
