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
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAndComposeIdentity(t *testing.T) {
	cases := []struct{ from, name, email string }{
		{"Mario Rossi <mario@example.com>", "Mario Rossi", "mario@example.com"},
		{`"Mario Rossi" <mario@example.com>`, "Mario Rossi", "mario@example.com"},
		{"mario@example.com", "", "mario@example.com"},
		{"Mario Rossi", "Mario Rossi", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		name, email := parseFromIdentity(c.from)
		if name != c.name || email != c.email {
			t.Fatalf("parseFromIdentity(%q) = (%q, %q), want (%q, %q)", c.from, name, email, c.name, c.email)
		}
	}
	if got := composeFrom("Mario Rossi", "mario@example.com"); got != "Mario Rossi <mario@example.com>" {
		t.Fatalf("composeFrom = %q", got)
	}
	if got := composeFrom("", "mario@example.com"); got != "mario@example.com" {
		t.Fatalf("composeFrom email only = %q", got)
	}
}

func TestLoadConfigMigratesIdentity(t *testing.T) {
	dir := t.TempDir()

	oldPath := filepath.Join(dir, "old.json")
	if err := os.WriteFile(oldPath, []byte(`{"default_from":"Davide <davide@example.com>"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(oldPath)
	if cfg.DefaultName != "Davide" || cfg.DefaultEmail != "davide@example.com" {
		t.Fatalf("migrated identity = (%q, %q)", cfg.DefaultName, cfg.DefaultEmail)
	}
	if cfg.fromHeader() != "Davide <davide@example.com>" {
		t.Fatalf("fromHeader = %q", cfg.fromHeader())
	}

	newPath := filepath.Join(dir, "new.json")
	if err := os.WriteFile(newPath, []byte(`{"default_name":"Davide","default_email":"d@example.org","default_from":"Vecchio <vecchio@example.com>"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = loadConfig(newPath)
	if cfg.DefaultName != "Davide" || cfg.DefaultEmail != "d@example.org" || cfg.DefaultFrom != "Davide <d@example.org>" {
		t.Fatalf("separate fields not preferred/synced: %+v", cfg)
	}
}

func TestValidateEmail(t *testing.T) {
	for _, ok := range []string{"mario@example.com", "mario@host", "a.b+c@sub.example.org"} {
		if err := validateEmail(ok); err != nil {
			t.Fatalf("validateEmail(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "mario", "mario@", "@example.com", "ma rio@example.com", "mario@@example.com", "Mario <mario@example.com>", "mario@example.com\r\nBcc: x@y.z"} {
		if err := validateEmail(bad); err == nil {
			t.Fatalf("validateEmail(%q) = nil, want error", bad)
		}
	}
}

func TestStripSignatureAndQuote(t *testing.T) {
	body := "Ciao a tutti,\nquesto è il messaggio.\n\n-- \nMario\nhttps://example.com"
	if got := stripSignature(body); got != "Ciao a tutti,\nquesto è il messaggio." {
		t.Fatalf("stripSignature = %q", got)
	}
	if got := quoteText(body); strings.Contains(got, "Mario") || !strings.Contains(got, "> Ciao a tutti,") {
		t.Fatalf("quoteText kept the signature: %q", got)
	}
	// "--" without trailing space, and already-quoted delimiter.
	if got := stripSignature("Testo\n--\nFirma"); got != "Testo" {
		t.Fatalf("stripSignature -- = %q", got)
	}
	if got := stripSignature("> citazione\n> -- \n> firma citata\nRisposta"); got != "> citazione" {
		t.Fatalf("stripSignature quoted = %q", got)
	}
	// No delimiter: unchanged apart from trimming.
	if got := stripSignature("Solo testo\ncon -- trattini in mezzo"); got != "Solo testo\ncon -- trattini in mezzo" {
		t.Fatalf("stripSignature without delimiter = %q", got)
	}
	if got := quoteText("-- \nSolo firma"); got != "\n" {
		t.Fatalf("quoteText signature only = %q", got)
	}
}

func TestRenderBodyHTMLLinkifies(t *testing.T) {
	got := string(renderBodyHTML("Vedi https://example.com/pagina?a=1&b=2 e www.example.org, oppure (https://x.it)."))
	for _, want := range []string{
		`<a href="https://example.com/pagina?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">https://example.com/pagina?a=1&amp;b=2</a>`,
		`<a href="https://www.example.org" target="_blank" rel="noopener noreferrer">www.example.org</a>,`,
		`(<a href="https://x.it" target="_blank" rel="noopener noreferrer">https://x.it</a>).`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("renderBodyHTML lacks %q in:\n%s", want, got)
		}
	}
}

func TestRenderBodyHTMLEscapesMarkup(t *testing.T) {
	got := string(renderBodyHTML(`<script>alert(1)</script> javascript:alert(2) <a href="https://evil.example">click</a>`))
	if strings.Contains(got, "<script>") || strings.Contains(got, `<a href="https://evil.example">click</a>`) {
		t.Fatalf("markup not escaped:\n%s", got)
	}
	if !strings.Contains(got, "&lt;script&gt;") {
		t.Fatalf("expected escaped script tag:\n%s", got)
	}
	// The bare URL inside the escaped tag is linkified, which is fine:
	// it points where it says it points.
	if !strings.Contains(got, `href="https://evil.example"`) {
		t.Fatalf("expected linkified bare URL:\n%s", got)
	}
}

func TestTemplateIdentityFieldsAndBodyLinks(t *testing.T) {
	tmpl, err := template.New("index").Funcs(templateFuncs).Parse(htmlTemplate)
	if err != nil {
		t.Fatalf("parse template: %v", err)
	}
	data := PageData{
		Groups:       []GroupInfo{{Name: "misc.test"}},
		CurrentGroup: "misc.test",
		DefaultFrom:  "Davide <davide@example.com>",
		ConfigMode:   true,
		Version:      appVersion,
		CSRFToken:    "tok",
		MobileView:   "content",
		Config: Config{
			NNTPServer: "news.example.org:119", ListenAddr: "127.0.0.1:8080",
			DefaultName: "Davide", DefaultEmail: "davide@example.com",
		},
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		t.Fatalf("execute config template: %v", err)
	}
	html := buf.String()
	for _, want := range []string{`name="default_name" value="Davide"`, `name="default_email" value="davide@example.com"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("config page lacks %q", want)
		}
	}
	if strings.Contains(html, `name="default_from"`) {
		t.Fatal("config page still has the combined default_from field")
	}

	data.ConfigMode = false
	data.SelectedArticle = &Article{Number: 1, Subject: "Prova", Author: "Mario <m@example.com>", Body: "Link: https://example.com"}
	buf.Reset()
	if err := tmpl.Execute(&buf, data); err != nil {
		t.Fatalf("execute article template: %v", err)
	}
	if !strings.Contains(buf.String(), `<a href="https://example.com" target="_blank" rel="noopener noreferrer">https://example.com</a>`) {
		t.Fatalf("article body link not rendered:\n%s", buf.String())
	}
}
