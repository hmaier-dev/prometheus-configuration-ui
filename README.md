# Prometheus Config UI (POC)

Web-Oberfläche zum Bearbeiten der Prometheus-Konfiguration: **Scrape-Jobs, Alerts/Recording Rules,
Targets (file_sd) und globale Einstellungen**. Datenbasis ist immer das Git-Repository (Gitea);
Änderungen werden aus der UI heraus committet, mit dem angemeldeten Benutzer als Autor.

![Jobs](docs/jobs.png)

## Was kann es?

| Bereich | Was geht in der UI |
|---|---|
| **Scrape-Jobs** | Jobs aus der `prometheus.yml` **und** aus allen Dateien von `scrape_config_files` (z.B. `scrape/*.yml`), nach Datei gruppiert und filterbar. Anlegen (auch in neuer Datei), duplizieren, zwischen Dateien verschieben, löschen. Formular für Intervall, Timeout, Pfad, Scheme, `honor_labels`, Params, statische Targets mit Labels, `file_sd_configs`, Basic Auth / Bearer, TLS, `relabel_configs` / `metric_relabel_configs`. Alles andere (Kubernetes-/Consul-/DNS-SD, oauth2, Limits …) als YAML-Feld mit Vorlagen. |
| **Alerts & Regeln** | Regeldateien aus `rule_files` (auch Globs), Gruppen, Alerts und Recording Rules. Severity per Klick, Labels, Annotations (mehrzeilig, Templates), neue Regeldatei inkl. Eintrag in `rule_files`. |
| **Targets** | file_sd-Dateien (YAML/JSON) bearbeiten, Übersicht aller statischen Targets. Im Job: beliebig viele Target-Dateien eintragen (fehlende werden angelegt) oder die statischen Targets per Klick in eine Target-Datei auslagern. |
| **Global & Weiteres** | `global` (Intervalle, `external_labels`), `rule_files`, sowie `alerting`, `remote_write`, `storage` usw. als YAML-Blöcke. |
| **YAML-Dateien** | Experten-Modus: jede Datei als Text bearbeiten. Eingebundene Dateien oben, alle weiteren YAML/JSON-Dateien des Repos darunter. |
| **Änderungen** | Diff aller eigenen Änderungen, Prüfung mit `promtool`, Commit & Push **oder** Pull Request in Gitea. |
| **Historie** | `git log` mit Autor, Datum, Link zum Commit in Gitea, filterbar nach Datei. |
| **Git-Anbindung** | Repo-URL, Branch, Token, Pfad der `prometheus.yml`, Direkt-Commit vs. PR, Verbindungstest. |

![Regel bearbeiten](docs/rule-edit.png)

### Wer steht im Commit?

Jeder Commit aus der UI ist als solcher erkennbar und nennt, wer die Änderung gemacht hat:

```
[Config UI] Job geändert: node

- Job geändert: node
- Target-Datei angelegt: targets/node-extra.yml

Changed-By: Erika Muster <erika@example.com>
Changed-Via: Prometheus Config UI (https://promgui.example.com)
```

* **Präfix** `[Config UI]` vor der ersten Zeile, damit es auch in der Commit-Liste von Gitea und in
  `git log --oneline` sichtbar ist (`COMMIT_PREFIX`, `-` schaltet es ab).
* **Signatur** am Ende: `Changed-By` (Name + E-Mail) und `Changed-Via` (die UI und ihre `BASE_URL`).
  Beides hängt der Server an, es lässt sich im Commit-Formular nicht entfernen.
* **Author** = dieselbe Person. Gitea ordnet den Commit über die E-Mail dem Benutzerkonto zu.
  * Mit Login (`AUTH_MODE=oidc`/`proxy`): der angemeldete Benutzer.
  * Ohne Login (Standard): Name und E-Mail werden im Commit-Formular abgefragt (Name ist Pflicht)
    und im Browser für den nächsten Commit gemerkt. Das ist eine Angabe, keine geprüfte Identität.
* **Committer** = der Service-Account (`GIT_BOT_NAME` / `GIT_BOT_EMAIL`), dessen Token pusht.
  Ein Commit von der Kommandozeile hat dagegen weder Präfix noch Signatur, und Author und Committer sind meist gleich.

### Ablauf für die Nutzer

1. Im Browser bearbeiten → „Übernehmen“. Die Änderung ist jetzt ein **persönlicher Entwurf**
   (überlebt Neustarts, andere sehen ihn nicht).
2. Unter **Änderungen** den Diff ansehen, ggf. „Prüfen“, Commit-Nachricht anpassen
   (wird automatisch aus den Aktionen vorbelegt, z.B. „Alert hinzugefügt: DiskFull“).
3. **Commit & Push** bzw. **Pull Request erstellen**. Vorher läuft immer
   `promtool check config` + `promtool check rules`. Bei Fehlern wird **nichts** committet.

![Änderungen](docs/changes.png)

### Sicherheitsnetze

* **Validierung** mit `promtool` (im Image enthalten) vor jedem Commit.
* **Konflikterkennung:** Hat jemand dieselbe Datei inzwischen direkt im Git geändert, wird der Commit
  abgelehnt und die Datei in der UI als Konflikt markiert. Es wird nie etwas überschrieben.
* **Kommentare und Formatierung bleiben erhalten:** Änderungen werden knotenweise in das bestehende YAML
  eingearbeitet (inkl. Kommentaren, Reihenfolge und Leerzeilen). Der Git-Diff zeigt nur, was sich wirklich geändert hat.
* Das Token liegt nie in `.git/config` und taucht nicht in der Prozessliste auf (Übergabe per `GIT_CONFIG_*`-Umgebung).
* Session-Cookies sind HMAC-signiert, `HttpOnly`, `SameSite=Lax`. Schreibende Anfragen werden nur mit dem `HX-Request`-Header von htmx angenommen (CSRF-Schutz).

## Schnellstart mit Gitea

### 1. Service-Account + Token (zum Pushen)

* In Gitea einen Benutzer z.B. `promgui-bot` anlegen und ihm **Schreibrechte** auf das Config-Repo geben
  (Collaborator oder Team mit Write).
* Als dieser Benutzer: *Einstellungen → Anwendungen → Token generieren*, Berechtigung
  **repository: Read and Write**. Das ist `GIT_TOKEN`.

### 2. Optional: Login per OIDC

Standardmäßig ist der Login **aus** (`AUTH_MODE=none`). Dann kann jeder, der die UI erreicht,
committen. Den Namen für Commit und Signatur gibt man beim Committen selbst an. Das passt für ein
internes Netz. Soll der Name aus einem echten Login kommen, den Login einschalten:
`AUTH_MODE=oidc` plus OAuth2-Anwendung (Gitea ist OIDC-Provider):


* *Site-Administration → Integrationen → Anwendungen* (oder in den Org-/User-Einstellungen):
  neue OAuth2-Anwendung, **Redirect URI** `https://<promgui-host>/auth/callback`, „Vertraulicher Client“.
* Client-ID / Secret → `OIDC_CLIENT_ID` / `OIDC_CLIENT_SECRET`, `OIDC_ISSUER=https://gitea.example.com/`
  (mit abschließendem `/`, genau wie `ROOT_URL` von Gitea).
* Gitea liefert im Scope `groups` die Orgs/Teams mit (`monitoring`, `monitoring:owners`).
  Damit kann `ADMIN_GROUPS` steuern, wer die Git-Anbindung ändern darf (siehe unten).

Jeder andere OIDC-Provider (Keycloak, Authentik, Entra ID, …) funktioniert genauso.
Wer schon einen **oauth2-proxy** davor hat: `AUTH_MODE=proxy`, dann werden die Header
`X-Forwarded-Preferred-Username`, `X-Forwarded-Email`, `X-Forwarded-Groups` gelesen.

### 3. Starten

Die komplette Konfiguration steht in der `compose.yml` unter `environment:`. Werte eintragen
(mindestens `GIT_REPO_URL`, `GIT_TOKEN`, `PROM_CONFIG_PATH`; mit Login zusätzlich `BASE_URL` und `OIDC_*`), dann:

```bash
docker compose up -d --build
```

Hinweis: Wird die Git-Anbindung später in der UI gespeichert, liegen diese Werte in
`/data/settings.json` und haben Vorrang vor der `compose.yml`. Wer alles nur über Compose
steuern will, speichert dort nichts (oder löscht die Datei im Volume).

### SSL-Zertifikate (interne CA)

Die App vertraut den CA-Zertifikaten, die unter `/certs` liegen (`*.crt`, `*.pem`, `*.cer`, PEM-Format).
Am einfachsten wird das CA-Bundle des Hosts direkt hineingemountet, so ist es in der `compose.yml` schon eingetragen:

```yaml
volumes:
  - /etc/ssl/certs/ca-certificates.crt:/certs/ca.crt:ro      # Debian/Ubuntu
  # - /etc/pki/tls/certs/ca-bundle.crt:/certs/ca.crt:ro      # RHEL/Rocky/Alma/Fedora
```

Statt des ganzen Bundles geht auch nur die Firmen-CA, z.B. `./firmen-ca.crt:/certs/firmen-ca.crt:ro`.
Beim Start baut die App aus den System-CAs des Images und `/certs` ein Bundle (`/data/ca-bundle.pem`)
und gibt es git und Go explizit mit. Im Log steht dann:

```
level=INFO msg="CA-Zertifikate eingelesen" file=/certs/ca.crt count=140 ...
level=INFO msg="CA-Bundle für git und OIDC erstellt" file=/data/ca-bundle.pem count=146
```

Fehlen diese Zeilen, läuft noch ein altes Image (`docker compose up -d --build`).
Ein über `/etc/ssl/certs` gemountetes Verzeichnis wird auch erkannt, ist aber unnötig.

Die Server-Kette zeigt:

```bash
openssl s_client -connect gitea.example.com:443 -showcerts </dev/null
```

### Wer darf die Git-Anbindung ändern?

Bearbeiten und Committen darf jeder angemeldete Benutzer. Die Seite **Git-Anbindung**
(Repo-URL, Token, Commit-Modus) dürfen nur Admins ändern:

* Sind `ADMIN_USERS` **und** `ADMIN_GROUPS` leer (Default), ist jeder Admin.
* Sonst ist Admin, wessen Benutzername/E-Mail in `ADMIN_USERS` steht oder wer eine Gruppe aus `ADMIN_GROUPS` hat.
* Ist man kein Admin, zeigt die Seite an, was konfiguriert ist und welche Benutzerdaten und Gruppen
  vom Login angekommen sind. Das Container-Log enthält bei jedem Login dieselbe Information (`msg=Login`).
* Mit `AUTH_MODE=none` (Standard) ist jeder Admin.

![Kein Admin](docs/settings-noadmin.png)

Die UI läuft auf Port 8080 (dahinter am besten ein Reverse Proxy mit TLS, `BASE_URL` entsprechend setzen).
Fehlt etwas an der Git-Anbindung, landet man direkt auf der Seite **Git-Anbindung** und kann sie dort einrichten.
Dort gespeicherte Werte liegen in `/data/settings.json` und haben Vorrang vor den Umgebungsvariablen.

### Repo-Layout

Erwartet wird nur, dass die `prometheus.yml` irgendwo im Repo liegt (`PROM_CONFIG_PATH`).
Regel-, Scrape- und Target-Dateien werden aus `rule_files`, `scrape_config_files` und
`file_sd_configs` aufgelöst, relativ zur `prometheus.yml`. Wie bei Prometheus gelten relative
Pfade *innerhalb* einer Scrape-Datei (z.B. `file_sd_configs`) ab dem Ordner dieser Datei.
Absolute Pfade wie `/etc/prometheus/rules/*.yml` werden über `PROM_MOUNT_PATH` auf das Repo
abgebildet. Passt ein Eintrag auf keine Datei im Repo, zeigen „Alerts & Regeln“ bzw.
„Scrape-Jobs“ einen Hinweis. Ein Beispiel liegt in [`example/`](example/).

```
prometheus.yml        # global, rule_files, scrape_config_files: [scrape/*.yml]
rules/
  node.yml
scrape/               # Scrape-Jobs, eine oder mehrere pro Datei
  node.yml
  web.yml
targets/
  nginx.yml
```

Neue Jobs landen standardmäßig in der letzten Scrape-Datei. Im Job-Formular lässt sich die Datei
wählen oder eine neue anlegen (Ablage im Ordner des ersten `scrape_config_files`-Eintrags; passt
kein Eintrag, wird die Datei in `scrape_config_files` eingetragen). Job-Namen müssen über alle
Dateien eindeutig sein. Das prüft die UI beim Speichern und noch einmal vor dem Commit.
`promtool check config --syntax-only` prüft Scrape-Dateien nicht mit, daher wird jede einzeln geprüft.

## Konfiguration (Umgebungsvariablen)

| Variable | Default | Bedeutung |
|---|---|---|
| `BASE_URL` | `http://localhost:8080` | Öffentliche URL (OIDC-Redirect, Secure-Cookies bei https) |
| `AUTH_MODE` | `none` | `none` (kein Login), `oidc` oder `proxy` |
| `DEV_USER_NAME`, `DEV_USER_EMAIL` | `Prometheus Config UI` | Anzeigename in der UI bei `AUTH_MODE=none` |
| `COMMIT_PREFIX` | `[Config UI]` | Präfix der Commit-Betreffzeile, `-` = keins |
| `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` | | OIDC-Provider |
| `OIDC_SCOPES` | `openid,profile,email,groups` | |
| `OIDC_GROUPS_CLAIM` | `groups` | Claim mit Gruppen |
| `ADMIN_USERS` / `ADMIN_GROUPS` | leer = alle | Wer darf die Git-Anbindung ändern |
| `SESSION_SECRET` | zufällig, in `/data` | Schlüssel für Session-Cookies |
| `GIT_REPO_URL`, `GIT_BRANCH` | `main` | Config-Repository (HTTPS) |
| `GIT_USERNAME`, `GIT_TOKEN` | | Service-Account und Token |
| `PROM_CONFIG_PATH` | `prometheus.yml` | Pfad der Hauptdatei im Repo |
| `PROM_MOUNT_PATH` | `/etc/prometheus` | Mount-Pfad im Prometheus-Container |
| `COMMIT_MODE` | `direct` | `direct` oder `pr` |
| `GITEA_URL` | aus Repo-URL | Nur nötig, wenn Gitea unter anderem Pfad läuft |
| `GIT_BOT_NAME`, `GIT_BOT_EMAIL` | | Committer-Identität |
| `SYNC_INTERVAL` | `60s` | Wie oft der Stand aus Git geholt wird |
| `DATA_DIR` | `/data` | Arbeitskopie, Entwürfe, Einstellungen |
| `EXTRA_CA_CERTS` | `/certs` | CA-Zertifikate (PEM-Datei oder Verzeichnis) |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `LOG_FORMAT` | `text` | `text` oder `json` (slog) |

## Wie kommen die Änderungen zu Prometheus?

Das ist bewusst nicht Teil der UI, denn die Wahrheit liegt im Git. Übliche Wege:

* CI/CD (Gitea Actions, Ansible …) deployt bei Push auf `main` und ruft `POST /-/reload` auf
  (Prometheus mit `--web.enable-lifecycle`).
* Ein git-sync-Sidecar neben Prometheus zieht das Repo und triggert den Reload.

file_sd-Dateien liest Prometheus ohne Reload neu ein.

## Entwicklung

```bash
make test
```

```bash
make run-dev REPO=file:///pfad/zu/einem/bare-repo.git PROM_CONFIG_PATH=prometheus/prometheus.yml
```

* Backend: Go (stdlib `net/http` + `html/template`, `yaml.v3`, `go-oidc`), Git über die `git`-CLI.
* Frontend: serverseitig gerenderte Seiten mit [htmx](https://htmx.org) und Tailwind. Es gibt kein eigenes
  JavaScript-Framework im Browser: Links und Formulare laden per htmx neu, Editoren öffnen sich als Fragment
  im Seitenpanel, „+ Zeile“ holt eine neue Formularzeile vom Server. Formulare werden in Go ausgewertet (`forms.go`).
* CSS liegt fertig gebaut in `web/static/app.css`, `make css` nur nach Änderungen an Klassen.
  Alles ist per `go:embed` im Binary, es wird kein CDN benötigt.

| Datei | Inhalt |
|---|---|
| `main.go` | Server, periodischer Git-Sync |
| `auth.go` | OIDC-Login (PKCE), Proxy-Header-Modus, signierte Sessions, Admin-Prüfung |
| `git.go` | Clone/Sync, Commit mit Author/Committer, Push, Gitea-PR-API |
| `drafts.go` | Persönliche Entwürfe + Änderungsprotokoll pro Benutzer (in `/data/drafts`) |
| `core.go` | Auflösung von rule_files/scrape_config_files/file_sd, Entwürfe bearbeiten, promtool-Validierung, Commit |
| `jobs.go` | Scrape-Jobs über mehrere Dateien: Liste, Formular, Speichern, Verschieben, neue Scrape-Datei |
| `forms.go` | HTML-Formulare ↔ YAML (Jobs, Regeln, Targets, Global) |
| `certs.go` | CA-Zertifikate einlesen und Bundle für git/OIDC bauen |
| `logging.go` | slog-Setup (`LOG_LEVEL`, `LOG_FORMAT`) |
| `ui.go` | Routen, Seiten und htmx-Fragmente |
| `yamlutil.go` | Kommentar-erhaltendes Mergen in bestehendes YAML, YAML-Helfer, Diff |
| `web/templates/` | HTML-Templates (Layout, eine Datei pro Bereich) |
| `web/static/` | `app.css`, `vendor/htmx.min.js` |

## Grenzen des POC / nächste Schritte

* Nur HTTPS-Remotes mit Token (kein SSH).
* Entwürfe sind pro Benutzer; gleichzeitige Änderungen an *derselben* Datei werden erkannt, aber nicht automatisch gemergt.
* Keine feingranularen Rechte (wer darf welchen Job/Regeldatei ändern). Schutz des `main`-Branches lässt sich über den PR-Modus plus Branch Protection in Gitea abbilden.
* Alertmanager-Konfiguration (`alertmanager.yml`, Routing/Receiver) ist noch nicht als Formular umgesetzt, nur über den YAML-Editor.
* Ideen: PromQL-Vorschau gegen die laufende Prometheus-API, Alert-Templates/Katalog, Reload-Webhook nach Commit.
