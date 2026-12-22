package main

import (
	"net/mail"
	"strings"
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
