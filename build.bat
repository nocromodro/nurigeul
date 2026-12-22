@echo off
set VERSION=0.9.0-beta.1
echo Scaricamento dipendenze Go per nurigeul...
go mod download
if %errorlevel% neq 0 (
    echo Errore durante go mod download!
    pause
    exit /b %errorlevel%
)

if not exist dist mkdir dist

echo Compilazione per Windows (amd64)...
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
go build -trimpath -ldflags="-s -w" -mod=readonly -ldflags="-s -w -X main.appVersion=%VERSION%" -o dist
urigeul.exe .
if %errorlevel% neq 0 (
    echo Errore durante la compilazione!
    pause
    exit /b %errorlevel%
)

copy config.example.json dist\ >nul
echo Fatto! Eseguibile pronto in dist
urigeul.exe
pause
