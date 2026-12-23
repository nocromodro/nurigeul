# nurigeul (누리글) — NNTP Web Reader (v0.9.2)

Client NNTP (Usenet) autonomo con interfaccia web desktop/mobile, database SQLite locale (`nurigeul.db`), threading, ricerca locale, invio messaggi (`POST` con header `User-Agent: nurigeul 0.9.2`), evidenziazione dei propri messaggi (`TU`), killfile (`☠`) e sincronizzazione automatica in background.

## Avvio rapido

1. Estrai lo zip e apri il terminale nella cartella.
2. Allinea/scarica le dipendenze (genera `go.sum` se mancante):
   ```bash
   go mod tidy && go mod download
   ```
3. (Opzionale) Copia `config.example.json` in `config.json` e personalizza server, mittente (`default_from`) e porta.
4. Avvia **nurigeul**:
   ```bash
   go run main.go
   ```
   Il browser predefinito si aprirà automaticamente su **http://127.0.0.1:8080** (versione `v0.9.2` visibile nell'intestazione).

## Test

```bash
go vet ./... && go test -v ./...
```

## Compilazione eseguibile standalone

- **Windows:** doppio clic su `build.bat` (genera `dist/nurigeul.exe` con `VERSION=0.9.2`).
- **Linux / macOS / Raspberry Pi:** esegui `./build.sh` (genera i binari in `dist/` con `VERSION=0.9.2`).
