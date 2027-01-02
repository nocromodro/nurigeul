package main

import (
	"strings"
	"testing"
)

func TestHighlightTermsEscapesAndMarks(t *testing.T) {
	got := string(highlightTerms("Ciao <b>Go</b> e golang", "go"))
	if !strings.Contains(got, "<mark>Go</mark>") || !strings.Contains(got, "&lt;b&gt;") {
		t.Fatalf("unexpected highlight: %s", got)
	}
	if strings.Contains(got, "<b>") {
		t.Fatalf("unescaped html in highlight: %s", got)
	}
}

func TestCountUnreadReplies(t *testing.T) {
	setupTestDB(t, Config{DefaultName: "Davide", DefaultEmail: "davide@example.com"})
	_, err := db.Exec(`INSERT INTO subscriptions(group_name) VALUES ('it.test')`)
	if err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO articles(group_name, number, subject, author, date, message_id, references_hdr, read) VALUES ('it.test', ?, 's', ?, 'd', ?, ?, ?)`
	if _, err := db.Exec(ins, 1, "Davide <davide@example.com>", "<mine@x>", "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ins, 2, "Luis <luis@example.com>", "<r@x>", "<mine@x>", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ins, 3, "Luis <luis@example.com>", "<r2@x>", "<other@x>", 0); err != nil {
		t.Fatal(err)
	}
	if got := countUnreadReplies(); got != 1 {
		t.Fatalf("countUnreadReplies = %d, want 1", got)
	}
}

func TestTemplateHasThemeAndBackup(t *testing.T) {
	for _, want := range []string{"data-theme", "theme-toggle", "/backup", "/restore", "/mark-thread-read", "sync-errors"} {
		if !strings.Contains(htmlTemplate, want) {
			t.Errorf("template missing %q", want)
		}
	}
}

func TestHighlightTermsUnicodeNoPanic(t *testing.T) {
	for _, c := range [][2]string{
		{"İstanbul İSTANBUL", "i̇stanbul"},
		{"ﬀ ﬀ", "ﬀ"},
		{"ΣΣ σς", "σς"},
		{"Caffè CAFÈ", "cafè"},
	} {
		_ = highlightTerms(c[0], c[1])
	}
}

func TestLoadArticlePageUnreadOnly(t *testing.T) {
	setupTestDB(t, Config{})
	ins := `INSERT INTO articles(group_name, number, subject, author, date, message_id, references_hdr, read) VALUES ('it.test', ?, 's', 'a', 'd', ?, '', ?)`
	for i, read := range []int{1, 0, 1, 0} {
		if _, err := db.Exec(ins, i+1, string(rune('a'+i)), read); err != nil {
			t.Fatal(err)
		}
	}
	page, _ := loadArticlePage("it.test", "", 10, true, 0)
	if len(page) != 2 || page[0].Number != 2 || page[1].Number != 4 {
		t.Fatalf("unread page = %+v, want numbers 2 and 4", page)
	}
}

func TestLoadArticlePageUnreadKeepsSelected(t *testing.T) {
	setupTestDB(t, Config{})
	ins := `INSERT INTO articles(group_name, number, subject, author, date, message_id, references_hdr, read) VALUES ('it.test', ?, 's', 'a', 'd', ?, '', ?)`
	for i, read := range []int{1, 0, 1} {
		if _, err := db.Exec(ins, i+1, string(rune('x'+i)), read); err != nil {
			t.Fatal(err)
		}
	}
	page, _ := loadArticlePage("it.test", "", 10, true, 1)
	if len(page) != 2 || page[0].Number != 1 || page[1].Number != 2 {
		t.Fatalf("page = %+v, want selected 1 kept plus unread 2", page)
	}
}
