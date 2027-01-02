# nurigeul (누리글) — NNTP Web Reader

Client NNTP (Usenet) autonomo con interfaccia web desktop/mobile, database
SQLite locale, threading, ricerca locale, invio messaggi, killfile e
sincronizzazione automatica in background. Un singolo eseguibile, nessuna
installazione: lo avvii e si apre nel browser su `http://127.0.0.1:8080`.


![Screenshot di nurigeul](screenshot.png)

## Funzioni

- Lettura e invio su server NNTP, con TLS (porta 563), STARTTLS sulla 119 o in chiaro,
  autenticazione `AUTHINFO` opzionale
- Threading con collasso/espansione, evidenziazione dei propri messaggi
  (`TU`) e delle risposte ai propri messaggi
- Killfile per nascondere gli autori indesiderati
- Ricerca full-text locale (FTS5) su oggetto, autore e corpo dei
  messaggi scaricati, con prefissi e senza distinzione di accenti
- Sincronizzazione automatica in background con una sola connessione
  NNTP per tutti i gruppi, conteggio dei non letti e lista thread
  caricata a pagine con pulsante per i messaggi più vecchi
- Layout responsive e robusto al ridimensionamento: tre colonne su
  schermi grandi, lista gruppi che si collassa da sola quando lo spazio
  è poco, pannello singolo su mobile, titolo, About e configurazione
  sempre visibili in alto a destra, almeno 80 caratteri per riga nella
  finestra di composizione
- Tema chiaro/scuro che segue il sistema, con interruttore manuale
- Stato di sincronizzazione per gruppo, con l'errore esatto se un
  gruppo fallisce; badge nel titolo della scheda con non letti e
  risposte ai propri messaggi
- Segna un intero thread come letto con un clic, termini evidenziati
  nei risultati di ricerca
- Backup e ripristino di configurazione e database con un clic dalla
  pagina di configurazione
- URL cliccabili nel corpo dei messaggi, firma tagliata automaticamente
  quando rispondi, nome utente ed email configurabili separatamente
- Bozze salvate automaticamente nel browser e scorciatoie da
  tastiera (j/k per scorrere, Invio per aprire, n nuovo, r rispondi,
  / cerca)
- Protezione CSRF sui moduli web e avviso se l'interfaccia viene esposta
  oltre la rete locale

## Avvio rapido

Scarica l'eseguibile per il tuo sistema dalle
[release](https://github.com/nocromodro/nurigeul/releases), oppure compila
dai sorgenti (serve Go 1.22 o successivo):

```bash
git clone https://github.com/nocromodro/nurigeul.git
cd nurigeul
go run .
```

Il browser si apre automaticamente su **http://127.0.0.1:8080**. Al primo
avvio imposta server NNTP e mittente dalla pagina di configurazione
(icona ⚙), oppure copia `config.example.json` in `config.json` e
modificalo a mano prima di avviare.

### Docker

```bash
docker compose up -d --build
```

Poi apri **http://127.0.0.1:8080**. Configurazione, database e token
vivono nel volume `nurigeul-data`. La porta è pubblicata solo su
`127.0.0.1` perché l'interfaccia web non ha autenticazione; per
usarla da altri dispositivi della LAN modifica `docker-compose.yml`
solo su rete fidata. L'immagine si compila anche per arm64 e armv7
(Raspberry Pi / Orange Pi) con `docker buildx`.

## Configurazione

La configurazione vive in `config.json` accanto all'eseguibile e viene
creata/aggiornata dalla pagina ⚙. I campi principali:

| Campo | Significato |
| --- | --- |
| `nntp_server` | Server NNTP, es. `news.example.org:563` |
| `use_tls` | Connessione TLS (di solito con la porta 563) |
| `use_starttls` | STARTTLS sulla porta 119 (alternativo a `use_tls`) |
| `nntp_user` / `nntp_pass` | Credenziali, se il server le richiede |
| `default_name` | Nome utente del mittente, es. `Mario Rossi` |
| `default_email` | Email del mittente, es. `mario@example.com` |
| `signature` | Firma aggiunta in fondo ai messaggi |
| `listen_addr` | Indirizzo dell'interfaccia web, default `127.0.0.1:8080` |
| `sync_interval_sec` | Intervallo di sincronizzazione automatica |
| `max_articles` | Messaggi scaricati per gruppo a ogni sync |
| `keep_articles` | Messaggi da conservare per gruppo (0 = tutti) |

I messaggi scaricati sono salvati in `nurigeul.db` (SQLite) nella stessa
cartella. `config.json`, `nurigeul.db` e `.nurigeul-csrf-token` sono dati
personali: non condividerli e non committarli (sono già in `.gitignore`).

> **Nota di sicurezza:** l'interfaccia web non ha autenticazione, perché è
> pensata per l'uso locale. Lascia `listen_addr` su `127.0.0.1` a meno che
> tu non sappia esattamente cosa stai facendo.

## Compilazione

- **Linux / macOS / Raspberry Pi:** `./build.sh` genera in `dist/` gli
  eseguibili per Linux amd64/arm64/armv7 (Raspberry Pi 2), Windows amd64 e macOS arm64/amd64
- **Windows:** doppio clic su `build.bat`

## Sviluppo

```bash
go vet ./...
go test ./...
```

Il codice è diviso per area: `main.go` (avvio e gestori HTTP),
`ui.go` (interfaccia web incorporata nel binario), `nntp.go`
(protocollo e sincronizzazione), `db.go` (SQLite e ricerca),
`config.go` (configurazione) e `security.go` (validazione e CSRF),
con i test nei file `*_test.go`.

## Licenza

Copyright (C) 2026 nocromodro

nurigeul è software libero: puoi ridistribuirlo e/o modificarlo secondo i
termini della GNU General Public License pubblicata dalla Free Software
Foundation, versione 3 della licenza o (a tua scelta) qualsiasi versione
successiva. Vedi il file [LICENSE](LICENSE) per il testo completo.
