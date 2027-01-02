#!/bin/sh
set -eu
cd /data
# First run: create a container-friendly config. Inside the container
# nurigeul must listen on all interfaces; who can reach it is decided
# by the published port on the host (keep it on 127.0.0.1, the web UI
# has no authentication).
if [ ! -f config.json ]; then
  cat > config.json <<'JSON'
{
  "nntp_server": "news.nurigeul.invalid:119",
  "use_tls": false,
  "default_name": "Utente nurigeul",
  "default_email": "utente@example.com",
  "db_path": "nurigeul.db",
  "listen_addr": "0.0.0.0:8080",
  "sync_interval_sec": 120,
  "max_articles": 60,
  "keep_articles": 0,
  "open_browser": false
}
JSON
fi
exec nurigeul
