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
	"html/template"
	"strings"
	"testing"
)

func TestShortGroupName(t *testing.T) {
	cases := map[string]string{
		"php.general":             "php.general",
		"control":                 "control",
		"comp.lang.go":            "c.l.go",
		"it.discussioni.auto":     "i.d.auto",
		"alt.binaries.pictures.x": "a.b.p.x",
		"misc.test":               "misc.test",
	}
	for in, want := range cases {
		if got := shortGroupName(in); got != want {
			t.Fatalf("shortGroupName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTemplateResponsiveLayout(t *testing.T) {
	tmpl, err := template.New("index").Funcs(templateFuncs).Parse(htmlTemplate)
	if err != nil {
		t.Fatalf("parse template: %v", err)
	}
	data := PageData{
		Groups: []GroupInfo{
			{Name: "comp.lang.go", UnreadCount: 3},
			{Name: "php.general", UnreadCount: 0},
		},
		CurrentGroup: "comp.lang.go",
		DefaultFrom:  "Davide <davide@example.com>",
		Version:      appVersion,
		CSRFToken:    "test-token",
		MobileView:   "threads",
		Config:       Config{NNTPServer: "news.example.org:119", ListenAddr: "127.0.0.1:8080"},
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		t.Fatalf("execute template: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		"@media (max-width: 1599px)",
		"@media (max-width: 1366px)",
		"@media (max-width: 1100px)",
		"@media (max-width: 900px)",
		"@media (max-width: 768px)",
		`title="comp.lang.go"`,
		`<span class="group-name-short">c.l.go</span>`,
		`<span class="group-name-full">comp.lang.go</span>`,
		`id="groups-collapse-btn"`,
		`id="groups-expand-btn"`,
		"nurigeul_groups_collapsed",
		"body.groups-collapsed .groups-pane",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered page lacks %q", want)
		}
	}
}
