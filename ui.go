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
	"html"
	"html/template"
	"regexp"
	"strings"
	"unicode"
)

// shortGroupName abbreviates a newsgroup name for narrow screens by
// reducing every component except the last to its first letter:
// "comp.lang.go" -> "c.l.go", "it.discussioni.auto" -> "i.d.auto".
// Names with at most two components are returned unchanged.
func shortGroupName(name string) string {
	parts := strings.Split(name, ".")
	if len(parts) <= 2 {
		return name
	}
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] != "" {
			parts[i] = parts[i][:1]
		}
	}
	return strings.Join(parts, ".")
}

var reURL = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"']+`)

// renderBodyHTML escapes a message body for display and turns URLs into
// clickable links. Only http://, https:// and www. addresses are
// linkified; everything else stays plain escaped text, so a hostile
// article cannot inject markup.
func renderBodyHTML(text string) template.HTML {
	var b strings.Builder
	last := 0
	for _, loc := range reURL.FindAllStringIndex(text, -1) {
		raw := text[loc[0]:loc[1]]
		// Trailing punctuation usually belongs to the sentence, not
		// the URL: "vedi https://example.com." or "(https://x.it)".
		trimmed := strings.TrimRight(raw, ".,;:!?")
		for len(trimmed) > 0 {
			lastChar := trimmed[len(trimmed)-1]
			if (lastChar == ')' && strings.Count(trimmed, "(") < strings.Count(trimmed, ")")) ||
				(lastChar == ']' && strings.Count(trimmed, "[") < strings.Count(trimmed, "]")) ||
				(lastChar == '}' && strings.Count(trimmed, "{") < strings.Count(trimmed, "}")) {
				trimmed = trimmed[:len(trimmed)-1]
				continue
			}
			break
		}
		if trimmed == "" || strings.EqualFold(trimmed, "www.") {
			continue
		}
		href := trimmed
		if strings.HasPrefix(strings.ToLower(trimmed), "www.") {
			href = "https://" + trimmed
		}
		b.WriteString(html.EscapeString(text[last:loc[0]]))
		b.WriteString(`<a href="`)
		b.WriteString(html.EscapeString(href))
		b.WriteString(`" target="_blank" rel="noopener noreferrer">`)
		b.WriteString(html.EscapeString(trimmed))
		b.WriteString(`</a>`)
		last = loc[0] + len(trimmed)
	}
	b.WriteString(html.EscapeString(text[last:]))
	return template.HTML(b.String())
}

// highlightTerms escapes text and wraps search terms in <mark>,
// case-insensitively, comparing rune by rune so characters whose
// lowercase form has a different byte length cannot misalign it.
// Terms shorter than two runes are ignored.
func highlightTerms(text, query string) template.HTML {
	var terms [][]rune
	for _, t := range strings.Fields(query) {
		r := []rune(strings.ToLower(t))
		if len(r) >= 2 {
			terms = append(terms, r)
		}
	}
	if len(terms) == 0 {
		return template.HTML(template.HTMLEscapeString(text))
	}
	runes := []rune(text)
	lower := make([]rune, len(runes))
	for i, r := range runes {
		lower[i] = unicode.ToLower(r)
	}
	var b strings.Builder
	for i := 0; i < len(runes); {
		best := 0
		for _, t := range terms {
			if len(t) <= best || i+len(t) > len(runes) {
				continue
			}
			ok := true
			for j, tr := range t {
				if lower[i+j] != tr {
					ok = false
					break
				}
			}
			if ok {
				best = len(t)
			}
		}
		if best > 0 {
			b.WriteString("<mark>")
			b.WriteString(template.HTMLEscapeString(string(runes[i : i+best])))
			b.WriteString("</mark>")
			i += best
		} else {
			b.WriteString(template.HTMLEscapeString(string(runes[i])))
			i++
		}
	}
	return template.HTML(b.String())
}

var templateFuncs = template.FuncMap{
	"highlight":  highlightTerms,
	"add":        func(a, b int) int { return a + b },
	"hasPrefix":  strings.HasPrefix,
	"indent":     func(depth int) int { return 15 + (depth * 18) },
	"isMine":     isMineAuthor,
	"shortGroup": shortGroupName,
	"renderBody": renderBodyHTML,
}

const htmlTemplate = `<!DOCTYPE html>
<html lang="it">
<head>
	<meta charset="UTF-8">
	<meta name="viewport" content="width=device-width, initial-scale=1.0">
	<title>nurigeul (누리글) • NNTP Web Reader</title>
	<script>(function(){try{var t=localStorage.getItem('nurigeul_theme');if(t==='dark'||(!t&&window.matchMedia('(prefers-color-scheme: dark)').matches)){document.documentElement.dataset.theme='dark';}}catch(e){}})();</script>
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
		html[data-theme="dark"] {
			--beos-bg: #232323; --beos-panel: #2e2e2e; --beos-surface: #1b1b1b;
			--beos-ink: #e8e8e8; --beos-muted: #a8a8a8; --beos-border: #555555;
			--beos-light: #3a3a3a; --beos-title: #2a4d73; --beos-title-dark: #1d3752;
			--beos-select: #33506e;
		}
		html[data-theme="dark"] .item, html[data-theme="dark"] .item.reply,
		html[data-theme="dark"] .item.read { background: var(--beos-surface); color: var(--beos-ink); }
		html[data-theme="dark"] .item:hover { background: var(--beos-light); }
		html[data-theme="dark"] .subject, html[data-theme="dark"] .subj,
		html[data-theme="dark"] .item:not(.read) .subj,
		html[data-theme="dark"] .item:not(.read) .meta { color: var(--beos-ink); }
		html[data-theme="dark"] .item.read .subj, html[data-theme="dark"] .item.read .meta { color: var(--beos-muted); }
		html[data-theme="dark"] input, html[data-theme="dark"] textarea {
			background: var(--beos-surface); color: var(--beos-ink); border-color: var(--beos-border);
		}
		mark { background: var(--beos-accent); color: var(--beos-accent-ink); padding: 0 1px; }
		.sync-errors { padding: 6px 14px; font-size: 0.75em; color: var(--beos-danger); background: var(--beos-bg); overflow-wrap: anywhere; }
		.theme-toggle { background: transparent; border: 1px solid rgba(255,255,255,0.55); color: #ffffff; border-radius: 2px; cursor: pointer; padding: 2px 8px; font-size: 0.88em; }
		* { box-sizing: border-box; }
		body { font-family: system-ui, -apple-system, "Segoe UI", sans-serif; margin: 0; display: flex; flex-direction: column; height: 100vh; color: var(--beos-ink); background: var(--beos-bg); overflow: hidden; }
		.topbar { flex-shrink: 0; display: flex; justify-content: flex-end; align-items: center; gap: 4px 16px; padding: 6px 16px; background: var(--beos-title-dark); color: #ffffff; border-bottom: 1px solid #1b3652; flex-wrap: wrap; }
		.topbar .brand { font-weight: 700; letter-spacing: 0.3px; }
		.topbar .brand span { color: var(--beos-accent); font-size: 0.85em; font-weight: 500; }
		.topbar a { color: #ffffff; text-decoration: none; font-size: 0.88em; font-weight: 600; }
		.topbar a:hover { text-decoration: underline; }
		.topbar .settings-link { color: var(--beos-accent); font-size: 1.05em; }
		.layout { display: flex; flex: 1; min-height: 0; width: 100%; }
		.groups-pane { width: clamp(200px, 18vw, 310px); min-width: 180px; max-width: 460px; resize: horizontal; overflow: hidden; background: var(--beos-panel); color: var(--beos-ink); display: flex; flex-direction: column; flex-shrink: 0; border-right: 1px solid var(--beos-border); }
		.groups-header { padding: 11px 14px; font-weight: 700; background: var(--beos-title); color: #ffffff; font-size: 1.0em; letter-spacing: 0.3px; display: flex; align-items: baseline; gap: 6px; border-bottom: 1px solid var(--beos-title-dark); }
		.groups-header span { font-size: 0.8em; font-weight: 500; color: var(--beos-accent); }
		.sync-status { padding: 7px 14px; background: var(--beos-bg); color: var(--beos-muted); font-size: 0.75em; border-top: 1px solid var(--beos-border); }
		.group-list { flex: 1; overflow-y: auto; background: var(--beos-panel); }
		.group-item { display: flex; justify-content: space-between; align-items: center; gap: 8px; padding: 11px 14px; color: var(--beos-ink); text-decoration: none; font-size: 0.9em; border-bottom: 1px solid #c6c6c6; min-height: 42px; }
		.group-item:hover { background: var(--beos-light); }
		.group-item.active { background: var(--beos-title); color: #ffffff; font-weight: 600; }
		.group-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
		.group-name-short { display: none; }
		.badge { flex-shrink: 0; background: var(--beos-bg); color: var(--beos-ink); border: 1px solid var(--beos-border); padding: 1px 7px; border-radius: 3px; font-size: 0.78em; }
		.group-item.active .badge { background: var(--beos-accent); color: var(--beos-accent-ink); border-color: var(--beos-title-dark); font-weight: 700; }
		.sub-form { padding: 11px; background: var(--beos-bg); border-top: 1px solid var(--beos-border); }
		.sub-form input { width: 100%; padding: 8px 10px; border-radius: 2px; border: 1px solid var(--beos-border); background: var(--beos-surface); color: var(--beos-ink); font-size: 16px; margin-bottom: 8px; }
		.sub-form button { width: 100%; padding: 8px; background: var(--beos-accent); color: var(--beos-accent-ink); border: 1px solid #7a6200; border-radius: 2px; cursor: pointer; font-size: 0.88em; font-weight: 700; min-height: 38px; }
		.sub-form button:hover { background: #ffd633; }

		.threads-pane { width: 35%; min-width: 250px; border-right: 1px solid var(--beos-border); overflow-y: auto; background: var(--beos-panel); flex-shrink: 0; }
		header { padding: 10px 14px; background: var(--beos-title); color: #ffffff; display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 6px 8px; position: sticky; top: 0; z-index: 10; min-height: 50px; border-bottom: 1px solid var(--beos-title-dark); }
		.header-title { display: flex; align-items: center; gap: 8px; overflow: hidden; min-width: 0; }
		.header-title strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
		.actions { display: flex; flex-wrap: wrap; gap: 6px; flex: 1 1 auto; min-width: 0; justify-content: flex-end; align-items: center; }
		.btn { background: var(--beos-panel); color: var(--beos-ink); border: 1px solid #1b3652; padding: 5px 10px; border-radius: 2px; text-decoration: none; font-size: 0.82em; font-weight: 600; cursor: pointer; display: inline-flex; align-items: center; justify-content: center; white-space: nowrap; min-height: 30px; box-shadow: inset 1px 1px 0 var(--beos-light); }
		.btn:hover { background: var(--beos-light); }
		.btn-danger { background: var(--beos-danger); color: #ffffff; border-color: #7a150e; box-shadow: none; }
		.btn-danger:hover { background: #991b1b; }
		.btn-primary { background: var(--beos-accent); color: var(--beos-accent-ink); border-color: #7a6200; font-weight: 700; padding: 8px 14px; }
		.btn-primary:hover { background: #ffd633; }
		.mobile-back { display: none; }
		.pane-toggle { background: transparent; color: #ffffff; border: 1px solid rgba(255,255,255,0.55); border-radius: 2px; cursor: pointer; font-size: 13px; line-height: 1; padding: 3px 7px; }
		.pane-toggle:hover { background: rgba(255,255,255,0.18); }
		.pane-expand { display: none; background: var(--beos-accent); color: var(--beos-accent-ink); border-color: #7a6200; font-weight: 700; }
		@media (min-width: 769px) {
			body.groups-collapsed .groups-pane { display: none; }
			body.groups-collapsed .pane-expand { display: inline-flex; }
			body.groups-collapsed .threads-pane { width: 36%; }
		}

		.search-bar { display: flex; gap: 6px; padding: 8px 12px; background: var(--beos-bg); border-bottom: 1px solid var(--beos-border); }
		.search-bar input { flex: 1; min-width: 0; padding: 6px 10px; border: 1px solid var(--beos-border); border-radius: 2px; font-size: 0.88em; background: var(--beos-surface); color: var(--beos-ink); }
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
		.subject, .subj { font-weight: 700; margin-bottom: 3px; color: #000000; font-size: 0.93em; overflow-wrap: anywhere; }
		.meta { overflow-wrap: anywhere; }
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

		.content-pane { flex: 1; min-width: 0; padding: 22px; overflow-y: auto; background: var(--beos-surface); container-type: inline-size; }
		.msg-header { border-bottom: 1px solid var(--beos-border); padding-bottom: 14px; margin-bottom: 18px; display: flex; flex-wrap: wrap; justify-content: space-between; align-items: flex-start; gap: 8px 12px; }
		.actions-row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; min-width: 0; }
		.actions-row .btn { padding: 4px 8px; font-size: 0.78em; white-space: nowrap; }
		.btn-kill { background: #2c2c2c; color: #f5f5f5; border-color: #111111; font-size: 0.9em; line-height: 1; }
		.btn-kill:hover:not(:disabled) { background: #8f1d1d; border-color: #5c1010; color: #ffffff; }
		.btn-kill.killed, .btn-kill:disabled { background: #5c1010; border-color: #3d0909; color: #f3c6c6; opacity: 0.75; cursor: default; }
		.msg-header h2 { margin: 0 0 8px 0; font-size: 1.22em; color: var(--beos-title-dark); }
		pre a { color: var(--beos-title); overflow-wrap: anywhere; }
		pre { white-space: pre-wrap; overflow-wrap: anywhere; font-family: ui-monospace, SFMono-Regular, monospace; font-size: 0.91em; line-height: 1.55; color: var(--beos-ink); }
		.alert { padding: 11px 14px; font-size: 0.9em; margin-bottom: 14px; border-radius: 2px; border: 1px solid var(--beos-border); }
		.error { background: #fde8e8; color: var(--beos-danger); border-color: #d98282; }
		.success { background: #eef6e8; color: #245318; border-color: #88b077; }
		.form-group { margin-bottom: 14px; }
		label { display: block; font-weight: 600; margin-bottom: 5px; font-size: 0.9em; color: var(--beos-ink); }
		input[type="text"], textarea { width: 100%; padding: 9px 11px; border: 1px solid var(--beos-border); border-radius: 2px; font-family: inherit; font-size: 16px; background: var(--beos-surface); color: var(--beos-ink); }
		textarea { font-family: ui-monospace, monospace; height: 240px; resize: vertical; }
		/* Composizione: almeno 80 caratteri per riga. In monospace un
		   carattere e largo circa 0.6em, quindi 80 caratteri = 48em:
		   il font scala con la larghezza del pannello (100cqw). */
		#compose-form textarea[name="body"] { font-size: clamp(11px, calc((100cqw - 64px) / 48), 16px); line-height: 1.45; height: clamp(240px, calc(100vh - 400px), 560px); }


		/* Schermi sotto il Full HD: colonne piu strette, nomi abbreviati. */
		@media (max-width: 1599px) {
			.groups-pane { width: 232px !important; min-width: 190px; }
			.threads-pane { width: 31%; }
			.content-pane { padding: 16px; }
			.group-item { padding: 9px 11px; }
			.item { padding: 9px 11px; }
			.btn { padding: 5px 8px; }
			.groups-header { flex-wrap: nowrap; white-space: nowrap; padding: 9px 10px; font-size: 0.88em; gap: 4px; }
			header { flex-wrap: wrap; padding: 8px 10px; row-gap: 6px; }
			.header-title { flex: 1 1 100%; }
			.actions { flex-wrap: wrap; }
		}
		@media (max-width: 1366px) {
			.groups-pane { width: 202px !important; min-width: 168px; }
			.threads-pane { width: 29%; }
			.groups-header { padding: 9px 10px; font-size: 0.92em; }
			.group-item { padding: 8px 10px; font-size: 0.85em; min-height: 36px; }
			.sync-status { padding: 6px 10px; overflow-wrap: anywhere; }
			.sub-form { padding: 8px; }
			.item { padding: 8px 10px; min-height: 40px; }
			.thread-row.reply-row > a.item, .thread-row.reply-row > div.item { padding-left: 18px; }
			.thread-row[data-depth="2"] > a.item, .thread-row[data-depth="2"] > div.item { padding-left: 30px; }
			.thread-row[data-depth="3"] > a.item, .thread-row[data-depth="3"] > div.item { padding-left: 42px; }
			.thread-row[data-depth="4"] > a.item, .thread-row[data-depth="4"] > div.item { padding-left: 54px; }
			header { padding: 8px 10px; flex-wrap: wrap; }
			.actions { flex-wrap: wrap; justify-content: flex-end; }
			.msg-header { flex-wrap: wrap; }
			.actions-row { flex-wrap: wrap; }
			.content-pane { padding: 14px; }
			pre { font-size: 0.86em; }
		}
		@media (max-width: 1100px) {
			.groups-pane { width: 170px !important; min-width: 148px; }
			.threads-pane { width: 28%; }
			.group-name-full { display: none; }
			.group-name-short { display: inline; }
			.group-item { font-size: 0.82em; }
			.badge { padding: 0 5px; font-size: 0.72em; }
			.subject, .subj { font-size: 0.88em; }
			.meta { font-size: 0.74em; }
		}
		@media (max-width: 900px) {
			.groups-pane { width: 150px !important; min-width: 132px; }
			.threads-pane { width: 30%; }
			.group-item { padding: 7px 8px; }
			.sub-form input { font-size: 14px; padding: 7px 8px; }
			.content-pane { padding: 12px; }
		}
		@media (max-width: 768px) {
			.groups-pane, .threads-pane, .content-pane {
				display: none;
				width: 100%;
				height: auto;
				border-right: none;
			}
			body.view-groups .groups-pane { display: flex; width: 100% !important; min-width: 0; }
			.group-name-full { display: inline; }
			.group-name-short { display: none; }
			.pane-toggle, .pane-expand { display: none !important; }
			body.view-threads .threads-pane { display: block; min-width: 0; }
			body.view-content .content-pane { display: block; padding: 16px; }
			.mobile-back { display: inline-flex; }
			.msg-header { flex-direction: column; }
			.msg-header .actions-row { display: flex; flex-direction: row; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: 6px; width: auto; margin-top: 6px; }
			.msg-header .actions-row .btn { padding: 4px 7px; font-size: 0.74em; white-space: nowrap; }
		}
	</style>
</head>
<body class="view-{{.MobileView}}">
	<div class="topbar"><span class="brand">nurigeul <span>누리글</span> <span>v{{.Version}}</span></span><a href="{{.RepoURL}}" target="_blank" rel="noopener noreferrer" title="About / GitHub">About</a><a class="settings-link" href="/?config=1" title="Configurazione">⚙ Configurazione</a><button type="button" class="theme-toggle" id="theme-toggle" title="Tema chiaro/scuro">🌙 Tema</button></div>
	<div class="layout">
	<div class="groups-pane">
		<div class="groups-header" style="display:flex;justify-content:space-between;align-items:center;"><span style="color:#ffffff;">Gruppi</span><button type="button" id="groups-collapse-btn" class="pane-toggle" title="Nascondi la lista dei gruppi" aria-label="Nascondi la lista dei gruppi">&laquo;</button></div>
		<div class="group-list" id="group-list">
			{{range .Groups}}
			<a class="group-item {{if eq .Name $.CurrentGroup}}active{{end}}" href="/?group={{.Name}}" data-group="{{.Name}}" title="{{.Name}}">
				<span class="group-name"><span class="group-name-full">{{.Name}}</span><span class="group-name-short">{{shortGroup .Name}}</span></span>
				<span class="badge" style="{{if eq .UnreadCount 0}}display:none;{{end}}">{{.UnreadCount}}</span>
			</a>
			{{end}}
		</div>
		<div class="sync-status" id="sync-status">Ultimo sync: {{.LastSyncTime}}</div>
		{{range .SyncResults}}{{if not .OK}}<div class="sync-errors">⚠ {{.Group}}: {{.Error}}</div>{{end}}{{end}}
		<form class="sub-form" method="POST" action="/subscribe">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
			<input type="text" name="group" placeholder="es. it.test" required>
			<button type="submit">+ Iscriviti</button>
		</form>
	</div>

	<div class="threads-pane">
		<header>
			<div class="header-title">
				<a class="btn mobile-back" href="/?view=groups">← Gruppi</a>
				<button type="button" id="groups-expand-btn" class="btn pane-expand" title="Mostra la lista dei gruppi">&raquo; Gruppi</button>
				<strong>{{.CurrentGroup}}</strong>
			</div>
			<div class="actions">
				<a class="btn" id="new-msg-btn" href="/?group={{.CurrentGroup}}&compose=1" title="Nuovo messaggio (n)">+ Nuovo</a>
				<form method="POST" action="/mark-read" style="display:inline;margin:0;">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn" title="Segna tutti come letti">✓ Letti</button>
				</form>
				<form method="POST" action="/mark-unread" style="display:inline;margin:0;">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn" title="Segna tutti come non letti">↺ Non letti</button>
				</form>
				<a class="btn{{if .UnreadOnly}} btn-primary{{end}}" href="/?group={{urlquery .CurrentGroup}}{{if .SearchQuery}}&q={{urlquery .SearchQuery}}{{end}}{{if not .UnreadOnly}}&unread=1{{end}}" title="Mostra solo i messaggi non letti" aria-pressed="{{.UnreadOnly}}">● Non letti</a>
				<button type="button" class="btn" id="collapse-all-threads" title="Collassa tutti i thread">▸ Tutti</button>
				<button type="button" class="btn" id="expand-all-threads" title="Espandi tutti i thread">▾ Tutti</button>
				<form method="POST" action="/sync" style="display:inline;margin:0;"><input type="hidden" name="csrf_token" value="{{.CSRFToken}}"><input type="hidden" name="group" value="{{.CurrentGroup}}"><button type="submit" class="btn" title="Sincronizza ora">↻</button></form>
				<form method="POST" action="/unsubscribe" style="display:inline;margin:0;" onsubmit="return confirm('Disiscriversi da {{.CurrentGroup}} ed eliminare i messaggi locali?');">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
					<input type="hidden" name="group" value="{{.CurrentGroup}}">
					<button type="submit" class="btn btn-danger" title="Disiscriviti">✕</button>
				</form>
			</div>
		</header>
		{{if .CurrentGroup}}
		<form class="search-bar" method="GET" action="/">
			<input type="hidden" name="group" value="{{.CurrentGroup}}">{{if .UnreadOnly}}<input type="hidden" name="unread" value="1">{{end}}
			<input type="text" id="search-input" name="q" value="{{.SearchQuery}}" placeholder="Cerca oggetto, autore o testo... ( / )">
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
			{{if $isRoot}}<form method="POST" action="/mark-thread-read" style="display:flex;margin:0;"><input type="hidden" name="csrf_token" value="{{$.CSRFToken}}"><input type="hidden" name="group" value="{{$.CurrentGroup}}"><input type="hidden" name="root" value="{{$art.Number}}"><button type="submit" class="thread-toggle" title="Segna tutto il thread come letto">✓</button></form>{{end}}
			{{if $art.KilledPlaceholder}}
			<div class="item {{if gt $art.Depth 0}}reply{{end}} killed-placeholder" title="Messaggio nascosto dal killfile">
				<div class="subj">{{if gt $art.Depth 0}}↳ {{end}}[messaggio nascosto]</div>
				<div class="meta">killfile • {{$art.Date}}</div>
			</div>
			{{else}}
			<a class="item {{if gt $art.Depth 0}}reply{{end}} {{if isMine $art.Author $.DefaultFrom}}mine{{end}} {{if $art.ReplyToMine}}reply-to-mine{{end}} {{if $art.Read}}read{{end}} {{if and $.SelectedArticle (eq $art.Number $.SelectedArticle.Number)}}active{{end}}" href="/?group={{urlquery $.CurrentGroup}}&msg={{$art.Number}}{{if $.UnreadOnly}}&unread=1{{end}}{{if $.SearchQuery}}&q={{urlquery $.SearchQuery}}{{end}}">
				<div class="subj">{{if gt $art.Depth 0}}↳ {{end}}{{highlight $art.Subject $.SearchQuery}}</div>
				<div class="meta">{{$art.Author}}{{if isMine $art.Author $.DefaultFrom}}<span class="mine-badge">Tu</span>{{end}}{{if $art.ReplyToMine}}<span class="reply-mine-badge">↻ A te</span>{{end}} • {{$art.Date}}</div>
			</a>
			{{end}}
		</div>
		{{end}}
		{{if .ArticlesHasMore}}
		<div style="padding:12px;text-align:center;">
			<a class="btn" href="/?group={{urlquery .CurrentGroup}}{{if .SearchQuery}}&q={{urlquery .SearchQuery}}{{end}}{{if .UnreadOnly}}&unread=1{{end}}&show={{.NextArticles}}">Mostra messaggi più vecchi</a>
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
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Server NNTP (host:porta)
					<input type="text" id="nntp-server-input" name="nntp_server" value="{{.Config.NNTPServer}}" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" id="use-tls-checkbox" name="use_tls" value="1" {{if .Config.UseTLS}}checked{{end}}>
					Usa TLS
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" id="use-starttls-checkbox" name="use_starttls" value="1" {{if .Config.UseStartTLS}}checked{{end}}>
					Usa STARTTLS (TLS sulla porta 119, alternativo a TLS)
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Utente NNTP (opzionale)
					<input type="text" name="nntp_user" value="{{.Config.NNTPUser}}" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Password NNTP (opzionale, lascia vuoto per non cambiarla)
					<input type="password" name="nntp_pass" value="" autocomplete="new-password" placeholder="••••••••" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;align-items:center;gap:8px;font-weight:600;">
					<input type="checkbox" name="clear_nntp_pass" value="1">
					Rimuovi la password salvata
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Nome utente (mittente)
					<input type="text" name="default_name" value="{{.Config.DefaultName}}" autocomplete="name" placeholder="es. Mario Rossi" style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
				</label>
				<label style="display:flex;flex-direction:column;gap:4px;font-weight:600;">
					Email (mittente)
					<input type="text" name="default_email" value="{{.Config.DefaultEmail}}" autocomplete="email" inputmode="email" placeholder="es. mario@example.com" required style="padding:8px;border:1px solid #d1d5db;border-radius:6px;">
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
			<h3 style="margin-top:28px;">Backup e ripristino</h3>
			<p style="max-width:600px;">Il backup contiene <code>config.json</code> e il database con messaggi, letti e killfile. Prima di un ripristino le copie attuali vengono salvate con suffisso <code>.pre-restore</code>.</p>
			<form method="POST" action="/backup"><input type="hidden" name="csrf_token" value="{{.CSRFToken}}"><button type="submit" class="btn btn-primary">⬇ Scarica backup</button></form>
			<form method="POST" action="/restore" enctype="multipart/form-data" style="display:flex;gap:10px;flex-wrap:wrap;align-items:center;max-width:600px;" onsubmit="return confirm('Ripristinare il backup? Configurazione e database attuali verranno sostituiti.');">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
				<input type="file" name="backup" accept=".zip" required>
				<button type="submit" class="btn">Ripristina backup</button>
			</form>
		{{else if .ComposeMode}}
			<div style="margin-bottom: 15px;">
				<a class="btn mobile-back" style="background:#6b7280;" href="/?group={{.CurrentGroup}}">← Indietro</a>
			</div>
			<h2>{{if .ReplyTo}}Rispondi a: {{.ReplyTo.Subject}}{{else}}Nuovo messaggio in {{.CurrentGroup}}{{end}}</h2>
			<form method="POST" action="/post" id="compose-form" data-draft-key="{{.CurrentGroup}}|{{if .ReplyTo}}reply-{{.ReplyTo.Number}}{{else}}new{{end}}">
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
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
					<textarea name="body" cols="80" wrap="soft" required>{{if .ReplyTo}}Il {{.ReplyTo.Date}}, {{.ReplyTo.Author}} ha scritto:
{{.QuotedBody}}{{end}}</textarea>
				</div>
				<div class="actions">
					<button type="submit" class="btn btn-primary">Pubblica su Usenet</button>
					<button type="button" class="btn" id="discard-draft-btn" style="background:#6b7280;">Scarta bozza</button>
					<span id="draft-status" style="align-self:center;color:#6b7280;font-size:0.9em;"></span>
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
				<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
						<input type="hidden" name="group" value="{{.CurrentGroup}}">
						<input type="hidden" name="author" value="{{.SelectedArticle.Author}}">
						{{if .SelectedKilled}}
						<button type="submit" class="btn btn-kill killed" disabled title="Utente già nel killfile">☠ Già nascosto</button>
						{{else}}
						<button type="submit" class="btn btn-kill" title="Nascondi utente (killfile)">☠</button>
						{{end}}
					</form>
					<a class="btn btn-primary" id="reply-btn" href="/?group={{.CurrentGroup}}&reply={{.SelectedArticle.Number}}" title="Rispondi (r)">Rispondi</a>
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
			<pre>{{renderBody .SelectedArticle.Body}}</pre>

		{{else}}
			<p style="color:#6b7280;">Benvenuto su <strong>nurigeul NNTP newsreader</strong>. Scegli un newsgroup nella colonna a sinistra o seleziona una discussione per leggerla.</p>
		{{end}}
	</div>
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
				var badge = '';
				if (data.unread_replies > 0) badge = '↻' + data.unread_replies + ' ';
				if (data.total_unread > 0) badge += '(' + data.total_unread + ') ';
				document.title = badge + 'nurigeul (누리글) • NNTP Web Reader';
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
		const themeToggle = document.getElementById('theme-toggle');
		if (themeToggle) themeToggle.addEventListener('click', () => {
			const dark = document.documentElement.dataset.theme === 'dark';
			if (dark) { delete document.documentElement.dataset.theme; try { localStorage.setItem('nurigeul_theme', 'light'); } catch (e) {} }
			else { document.documentElement.dataset.theme = 'dark'; try { localStorage.setItem('nurigeul_theme', 'dark'); } catch (e) {} }
		});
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
  // Keep the token in every form fresh: if nurigeul was restarted with
  // a different token while this tab stayed open, or the browser
  // restored the page from its back/forward cache, the forms would
  // otherwise submit a stale token and be rejected.
  function refreshCSRFToken() {
    fetch('/api/csrf-token').then(function(res) {
      if (!res.ok) return null;
      return res.json();
    }).then(function(data) {
      if (!data || !data.csrf_token) return;
      document.querySelectorAll('input[name="csrf_token"]').forEach(function(input) {
        input.value = data.csrf_token;
      });
    }).catch(function() {});
  }
  window.addEventListener('pageshow', function(event) {
    if (event.persisted) refreshCSRFToken();
  });
  window.addEventListener('focus', refreshCSRFToken);
  document.addEventListener('visibilitychange', function() {
    if (!document.hidden) refreshCSRFToken();
  });
})();
</script>
<script>
(function() {
  var pane = document.querySelector('.groups-pane');
  if (!pane) return;
  var key = 'nurigeul_groups_pane_w';
  var collapseKey = 'nurigeul_groups_collapsed';
  // La larghezza salvata vale solo su schermi larghi: sotto i 1600px
  // comandano le media query, cosi la preferenza non viene sovrascritta.
  function isWide() { return window.matchMedia('(min-width: 1600px)').matches; }
  if (isWide()) {
    var saved = parseInt(localStorage.getItem(key) || '', 10);
    if (!isNaN(saved) && saved >= 180 && saved <= 460) {
      pane.style.width = saved + 'px';
    }
  }
  if (typeof ResizeObserver !== 'undefined') {
    var ro = new ResizeObserver(function() {
      if (!isWide()) return;
      var w = Math.round(pane.getBoundingClientRect().width);
      if (w >= 180 && w <= 460) localStorage.setItem(key, String(w));
    });
    ro.observe(pane);
  }
  // Sotto i 1280px la lista dei gruppi si collassa da sola per
  // lasciare spazio a thread e messaggio. La scelta manuale con i
  // pulsanti vince finche la finestra non cambia fascia di larghezza;
  // il collasso automatico non sovrascrive la preferenza salvata.
  var narrow = window.matchMedia('(max-width: 1280px)');
  var manualChoice = false;
  function savedCollapsed() {
    try { return localStorage.getItem(collapseKey) === '1'; } catch (e) { return false; }
  }
  function applyCollapsed(collapsed) {
    document.body.classList.toggle('groups-collapsed', collapsed);
  }
  function setCollapsed(collapsed) {
    manualChoice = true;
    applyCollapsed(collapsed);
    try { localStorage.setItem(collapseKey, collapsed ? '1' : '0'); } catch (e) {}
  }
  applyCollapsed(narrow.matches ? true : savedCollapsed());
  function onWidthBandChange() {
    manualChoice = false;
    applyCollapsed(narrow.matches ? true : savedCollapsed());
  }
  if (narrow.addEventListener) narrow.addEventListener('change', onWidthBandChange);
  else if (narrow.addListener) narrow.addListener(onWidthBandChange);
  var collapseBtn = document.getElementById('groups-collapse-btn');
  var expandBtn = document.getElementById('groups-expand-btn');
  if (collapseBtn) collapseBtn.addEventListener('click', function() { setCollapsed(true); });
  if (expandBtn) expandBtn.addEventListener('click', function() { setCollapsed(false); });
})();
</script>
<script>
(function() {
  // Draft autosave: subject and body of the compose form are kept in
  // localStorage per group/reply, so a reload or a crash does not lose
  // a long message. The draft is cleared on publish or on demand.
  var form = document.getElementById('compose-form');
  if (form) {
    var key = 'nurigeul_draft_' + (form.dataset.draftKey || 'new');
    var subject = form.querySelector('input[name="subject"]');
    var body = form.querySelector('textarea[name="body"]');
    var status = document.getElementById('draft-status');
    try {
      var saved = JSON.parse(localStorage.getItem(key) || 'null');
      if (saved && (saved.subject || saved.body)) {
        if (subject && saved.subject) subject.value = saved.subject;
        if (body && saved.body) body.value = saved.body;
        if (status) status.textContent = 'Bozza ripristinata';
      }
    } catch (e) {}
    var timer = null;
    function saveDraft() {
      try {
        localStorage.setItem(key, JSON.stringify({
          subject: subject ? subject.value : '',
          body: body ? body.value : ''
        }));
        if (status) status.textContent = 'Bozza salvata';
      } catch (e) {}
    }
    [subject, body].forEach(function(el) {
      if (!el) return;
      el.addEventListener('input', function() {
        clearTimeout(timer);
        timer = setTimeout(saveDraft, 400);
      });
    });
    form.addEventListener('submit', function() {
      try { localStorage.removeItem(key); } catch (e) {}
    });
    var discard = document.getElementById('discard-draft-btn');
    if (discard) discard.addEventListener('click', function() {
      try { localStorage.removeItem(key); } catch (e) {}
      if (subject) subject.value = '';
      if (body) body.value = '';
      if (status) status.textContent = 'Bozza scartata';
    });
  }

  // Keyboard shortcuts: j/k move in the thread list, Enter opens,
  // n new message, r reply, / search. Ignored while typing.
  var rows = Array.prototype.slice.call(document.querySelectorAll('.thread-row a.item'));
  var current = -1;
  rows.forEach(function(a, i) { if (a.classList.contains('active')) current = i; });
  function focusRow(i) {
    if (i < 0 || i >= rows.length) return;
    current = i;
    rows.forEach(function(a) { a.style.outline = ''; });
    rows[i].style.outline = '2px solid var(--beos-accent)';
    rows[i].scrollIntoView({ block: 'nearest' });
  }
  document.addEventListener('keydown', function(e) {
    var tag = (e.target && e.target.tagName) || '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === 'j') { focusRow(Math.min(current + 1, rows.length - 1)); }
    else if (e.key === 'k') { focusRow(Math.max(current - 1, 0)); }
    else if (e.key === 'Enter' && current >= 0 && rows[current]) { window.location = rows[current].href; }
    else if (e.key === 'n') { var b = document.getElementById('new-msg-btn'); if (b) window.location = b.href; }
    else if (e.key === 'r') { var r = document.getElementById('reply-btn'); if (r) window.location = r.href; }
    else if (e.key === '/') {
      var q = document.getElementById('search-input');
      if (q) { e.preventDefault(); q.focus(); }
    }
  });
})();
</script>

</body>
</html>`
