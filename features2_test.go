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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func TestFTSMatchQueryEscapes(t *testing.T) {
	got := ftsMatchQuery(`ciao "mondo"  perché`)
	want := `"ciao"* "mondo"* "perché"*`
	if got != want {
		t.Fatalf("ftsMatchQuery = %q, want %q", got, want)
	}
	if ftsMatchQuery("   ") != "" {
		t.Fatal("empty query should give empty match")
	}
}

func TestFTSSearchBodyPrefixAndDiacritics(t *testing.T) {
	setupTestDB(t, Config{})
	insertArticle(t, "misc.test", 1, "Caffè e novità", "Alice <a@test>", 0)
	insertArticle(t, "misc.test", 2, "Altro argomento", "Bob <b@test>", 0)
	if _, err := db.Exec(`UPDATE articles SET body = 'il corpo parla di astronavi' WHERE number = 2`); err != nil {
		t.Fatal(err)
	}
	// Diacritic-insensitive subject search.
	page, _ := loadArticlePage("misc.test", "caffe", 10, false, 0)
	if len(page) != 1 || page[0].Number != 1 {
		t.Fatalf("caffe search = %+v", page)
	}
	// Prefix search on the body, indexed through the update trigger.
	page, _ = loadArticlePage("misc.test", "astron", 10, false, 0)
	if len(page) != 1 || page[0].Number != 2 {
		t.Fatalf("astron search = %+v", page)
	}
	// Deleted articles leave the index.
	if _, err := db.Exec(`DELETE FROM articles WHERE number = 2`); err != nil {
		t.Fatal(err)
	}
	page, _ = loadArticlePage("misc.test", "astronavi", 10, false, 0)
	if len(page) != 0 {
		t.Fatalf("after delete search = %+v", page)
	}
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestDialNNTPStartTLS(t *testing.T) {
	cert := selfSignedCert(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("200 fake ready\r\n"))
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch cmd := strings.TrimRight(line, "\r\n"); {
			case cmd == "CAPABILITIES":
				_, _ = conn.Write([]byte("101 Capability list follows\r\nVERSION 2\r\nSTARTTLS\r\nOVER\r\n.\r\n"))
			case cmd == "STARTTLS":
				_, _ = conn.Write([]byte("382 Continue with TLS\r\n"))
				tlsConn := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				conn = tlsConn
				r = bufio.NewReader(conn)
			case cmd == "QUIT":
				_, _ = conn.Write([]byte("205 Bye\r\n"))
				return
			default:
				_, _ = conn.Write([]byte("500 Unknown\r\n"))
			}
		}
	}()

	setupTestDB(t, Config{NNTPServer: listener.Addr().String(), UseStartTLS: true})
	insecureSkipVerifyForTests = true
	defer func() { insecureSkipVerifyForTests = false }()
	conn, raw, err := dialNNTP()
	if err != nil {
		t.Fatalf("dialNNTP with STARTTLS: %v", err)
	}
	defer conn.Close()
	if _, ok := raw.(*tls.Conn); !ok {
		t.Fatalf("connection is %T, want *tls.Conn after STARTTLS", raw)
	}
	conn.Cmd("QUIT")
}

func TestDialNNTPStartTLSNotAnnounced(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("200 fake ready\r\n"))
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if strings.TrimRight(line, "\r\n") == "CAPABILITIES" {
				_, _ = conn.Write([]byte("101 Capability list follows\r\nVERSION 2\r\nOVER\r\n.\r\n"))
			} else {
				_, _ = conn.Write([]byte("500 Unknown\r\n"))
			}
		}
	}()
	setupTestDB(t, Config{NNTPServer: listener.Addr().String(), UseStartTLS: true})
	if _, _, err := dialNNTP(); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected STARTTLS-not-announced error, got %v", err)
	}
}

func TestTemplateHasDraftAndShortcutHooks(t *testing.T) {
	for _, want := range []string{
		`id="compose-form"`, `data-draft-key=`, `nurigeul_draft_`,
		`id="discard-draft-btn"`, `id="search-input"`, `id="new-msg-btn"`,
		`id="reply-btn"`, `e.key === 'j'`, `e.key === '/'`,
		`name="use_starttls"`,
	} {
		if !strings.Contains(htmlTemplate, want) {
			t.Fatalf("template missing %q", want)
		}
	}
}
