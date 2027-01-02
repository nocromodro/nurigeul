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
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
)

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
		groups := getSubscriptions()
		totalUnread := 0
		for _, g := range groups {
			totalUnread += g.UnreadCount
		}
		json.NewEncoder(w).Encode(map[string]any{
			"last_sync":      tStr,
			"groups":         groups,
			"sync_results":   getSyncResults(),
			"total_unread":   totalUnread,
			"unread_replies": countUnreadReplies(),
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

	mux.HandleFunc("/mark-thread-read", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		group := strings.TrimSpace(r.FormValue("group"))
		rootNum, _ := strconv.Atoi(r.FormValue("root"))
		if group != "" && rootNum > 0 {
			var rootID, subject string
			_ = db.QueryRow(`SELECT COALESCE(message_id,''), subject FROM articles WHERE group_name = ? AND number = ?`, group, rootNum).Scan(&rootID, &subject)
			_, _ = db.Exec(`UPDATE articles SET read = 1 WHERE group_name = ? AND number = ?`, group, rootNum)
			if rootID != "" {
				_, _ = db.Exec(`UPDATE articles SET read = 1 WHERE group_name = ? AND COALESCE(references_hdr,'') LIKE ? ESCAPE '\'`, group, "%"+escapeLike(rootID)+"%")
			}
		}
		http.Redirect(w, r, "/?group="+url.QueryEscape(group), http.StatusSeeOther)
	})

	mux.HandleFunc("/backup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Metodo non consentito", http.StatusMethodNotAllowed)
			return
		}
		_, _ = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", "attachment; filename=nurigeul-backup-"+time.Now().Format("20060102-150405")+".zip")
		zw := zip.NewWriter(w)
		defer zw.Close()
		for _, name := range []string{configPath, getConfig().DBPath} {
			data, err := os.ReadFile(name)
			if err != nil {
				continue
			}
			fw, err := zw.Create(name)
			if err == nil {
				_, _ = fw.Write(data)
			}
		}
	})

	mux.HandleFunc("/restore", func(w http.ResponseWriter, r *http.Request) {
		// Keep background sync (and its database use) out of the way
		// while config and database files are swapped.
		nntpMu.Lock()
		defer nntpMu.Unlock()
		if r.Method != http.MethodPost {
			http.Redirect(w, r, "/?config=1", http.StatusSeeOther)
			return
		}
		fail := func(msg string) {
			http.Redirect(w, r, "/?config=1&err="+url.QueryEscape(msg), http.StatusSeeOther)
		}
		file, _, err := r.FormFile("backup")
		if err != nil {
			fail("Nessun file di backup ricevuto")
			return
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, 512<<20))
		if err != nil {
			fail("Lettura backup fallita")
			return
		}
		zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			fail("Il file non è un backup nurigeul valido")
			return
		}
		entries := map[string][]byte{}
		for _, f := range zr.File {
			if f.Name != configPath && f.Name != getConfig().DBPath && f.Name != "nurigeul.db" {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			data, _ := io.ReadAll(io.LimitReader(rc, 512<<20))
			rc.Close()
			entries[f.Name] = data
		}
		if len(entries) == 0 {
			fail("Backup senza config.json né database")
			return
		}
		if data, ok := entries[configPath]; ok {
			var probe Config
			if json.Unmarshal(data, &probe) != nil {
				fail("config.json nel backup non valido")
				return
			}
			_ = os.WriteFile(configPath+".pre-restore", mustReadFile(configPath), 0600)
			if err := os.WriteFile(configPath, data, 0600); err != nil {
				fail("Scrittura config fallita: " + err.Error())
				return
			}
			setConfig(loadConfig(configPath))
		}
		for name, data := range entries {
			if name == configPath {
				continue
			}
			target := getConfig().DBPath
			_ = db.Close()
			_ = os.WriteFile(target+".pre-restore", mustReadFile(target), 0600)
			if err := os.WriteFile(target, data, 0600); err != nil {
				initDB()
				fail("Scrittura database fallita: " + err.Error())
				return
			}
			_ = os.Remove(target + "-wal")
			_ = os.Remove(target + "-shm")
			initDB()
		}
		http.Redirect(w, r, "/?config=1&msg_ok="+url.QueryEscape("Backup ripristinato. Copie precedenti salvate con suffisso .pre-restore."), http.StatusSeeOther)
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
			UnreadOnly:   r.URL.Query().Get("unread") == "1",
			LastSyncTime: tStr,
			SyncResults:  getSyncResults(),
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
			keepNumber := 0
			if data.SelectedArticle != nil {
				keepNumber = data.SelectedArticle.Number
			}
			flat, hasMore := loadArticlePage(currentGroup, searchQuery, limit, data.UnreadOnly, keepNumber)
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
