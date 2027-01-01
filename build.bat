@echo off
if exist VERSION (set /p VERSION=<VERSION) else (set VERSION=0.9.9.75)

if not exist go.sum (
    echo go.sum mancante, eseguo go mod tidy...
    go mod tidy
    if %errorlevel% neq 0 (
        echo Errore durante go mod tidy!
        pause
        exit /b %errorlevel%
    )
)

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
go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=%VERSION%" -o dist\nurigeul.exe .
if %errorlevel% neq 0 (
    echo Errore durante la compilazione!
    pause
    exit /b %errorlevel%
)

copy config.example.json dist\ >nul
echo Fatto! Eseguibile pronto in dist\nurigeul.exe
pause
