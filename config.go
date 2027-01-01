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
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const configPath = "config.json"

var (
	appVersion = "0.9.9.75"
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

type SyncResult struct {
	Group string `json:"group"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type PageData struct {
	Groups          []GroupInfo
	CurrentGroup    string
	DefaultFrom     string
	SearchQuery     string
	UnreadOnly      bool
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
	SyncResults     []SyncResult
	MobileView      string
	Error           string
	Success         string
}

var (
	cfgMu           sync.RWMutex
	cfgWriteMu      sync.Mutex // serialises every config.json write
	csrfOnce        sync.Once
	csrfToken       string
	cfg             Config
	db              *sql.DB
	nntpMu          sync.Mutex
	syncStateMu     sync.RWMutex
	lastSyncTime    time.Time
	lastSyncResults []SyncResult
	decoder         = &mime.WordDecoder{
		CharsetReader: charsetReader,
	}
	reHTMLTags = regexp.MustCompile(`<[^>]*>`)
	// insecureSkipVerifyForTests is only enabled by tests with a
	// self-signed fake server; it is never set in normal runs.
	insecureSkipVerifyForTests bool
)

func mustReadFile(path string) []byte {
	data, _ := os.ReadFile(path)
	return data
}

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
