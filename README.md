# nuri(geul) (누리글) — NNTP Web Reader

Client NNTP (Usenet) autonomo con interfaccia web desktop/mobile, database SQLite locale (`nuri(geul).db`), threading, ricerca locale, invio messaggi (`POST` con header `User-Agent`) e sincronizzazione automatica in background.

## Avvio rapido

1. Estrai lo zip e apri il terminale nella cartella.
2. Scarica le dipendenze:
   ```bash
   go mod download
   ```
3. (Opzionale) Copia `config.example.json` in `config.json` e personalizza server, mittente e porta.
4. Avvia **nuri(geul)**:
   ```bash
   go run main.go
   ```
   Il browser predefinito si aprirà automaticamente su **http://127.0.0.1:8080**.

## Test

```bash
go test -v ./...
```

## Compilazione eseguibile standalone

- **Windows:** doppio clic su `build.bat` (genera `dist/nuri(geul).exe`).
- **Linux / macOS / Raspberry Pi:** esegui `./build.sh`.
