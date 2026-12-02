# How the parts connect

This file is how the parts fit together. Types live in `internal/core/core.go`.

## Programs (one binary, `tim`)

| Command | Runs as | Job |
|---|---|---|
| `tim helper` | root, has the Docker socket | Fixed list of actions on a unix socket (`internal/helper`) |
| `tim serve` | uid 911 (TIM_UID), no Docker | Web page, rules, checks, guard, proxy mux |
| `tim gate` | nobody, one per silo | The only way out for website traffic (`internal/gate`) |
| `tim probe` | one-shot | Tries to escape (`internal/probe`) |

## Networks

- `tim-core`: **internal** (no internet). Controller (aliases `tim-controller`, `tim`), Prowlarr,
  Sonarr/Radarr/Lidarr (they also keep their own network), cross-seed containers.
- `tim-<slug>-link`: **internal**. Gate (alias `gate`, also `tim-<slug>-gate`), browser
  (`tim-<slug>-browser`, port 5800), controller.
- `tim-<slug>-egress`: gluetun (alias `vpn`) and gate only.
- The controller also has one normal network, to publish port 8420.

Gate ports on the link network: 3128 browser proxy (no key), 3129 tracker-only proxy (key),
3130 address check through the torrent exit (key), 8080 relay to qBittorrent, 8000 relay to
gluetun's control server (header `X-API-Key: <CtrlKey>`).
Proxy login is user `tim`, password `<GateKey>`. See `gate.ProxyURL`.

## Controller ports

| Port | Where | What |
|---|---|---|
| 8420 | published | Web page and `/api` |
| 8421 | `tim-core` only | Torrent guard: looks like qBittorrent. URL base `/<slug>`, user = slug, password = `Silo.ArrPass` |
| 8422 | `tim-core` only | Proxy mux for Prowlarr: HTTP proxy, user = slug, password = `Silo.ProxyPass`. Forwards to that silo's gate:3129. User `general` (password in settings) is a direct exit that only reaches Prowlarr's own update sites and refuses every silo's domains |

Ports 8421/8422 must bind only to the controller's address on `tim-core`.

## Environment of `tim serve`

`TIM_DATA` (default `/data`: database `tim.db`, `master.key`), `TIM_HELPER_SOCK`, `TIM_LISTEN`
(`:8420`), `TIM_CORE_ALIAS` (default `tim`, looked up to find the tim-core address),
`TIM_HOME_IP` (tests only: skips asking for the home address), `TIM_TRUSTED_PROXY` (CIDRs whose
`X-Forwarded-For` is believed), `TIM_SECURE_COOKIE` (`1` behind https).

## Packages and owners

| Package | Exposes |
|---|---|
| `internal/store` | `Open(dir string) (*DB, error)`; `*DB` implements `core.Store` and `core.Auth` |
| `internal/qbit` | `New(baseURL, user, pass string, hc *http.Client) *Client`: small qBittorrent 5.x Web API client. `List`, `Transfer`, `Add(torrent []byte, opts)`, `Delete`, `Pause`, `Resume`, `Recheck`, `Trackers(hash)`, `Prefs`, `SetPrefs`, `SetPort`, `Version` |
| `internal/guard` | `CheckTorrent`, `CheckTrackerURL`, and `NewServer(store core.Store, target func(slug) (baseURL, user, pass string)) http.Handler` for port 8421 |
| `internal/egress` | `NewMux(store core.Store, ...) http.Handler` for port 8422 |
| `internal/arr` | `Prowlarr`, `App` (Sonarr/Radarr/Lidarr) clients and `Sync`/`Audit` |
| `internal/manager` | `New(store core.Store, h core.Helper, opts) *Manager` implements `core.Manager` |
| `internal/cross` | Builds `helper.CrossSetup`, decides sources, starts jobs, reads results |
| `internal/api` | `New(deps) http.Handler` for port 8420, all of `/api`, serves `web/dist` |
| `web/` | Svelte 5 + TypeScript + Vite. Builds to `web/dist` |

## HTTP API (port 8420)

JSON in and out. Session cookie `tim_session` (HttpOnly, SameSite=Strict). Every request that is
not GET must carry the header `X-TIM: 1` and, if `Origin` is present, it must match the host.
Errors: HTTP 4xx/5xx with `{"error":"plain sentence"}`. 401 = not logged in.
Secrets are write-only: responses give `""` for a secret and a matching `has_<field>: true`.
Sending `""` (or leaving it out) for a secret on update keeps the stored one.

| Call | Body -> answer |
|---|---|
| `GET /api/session` | `{set_up, logged_in, totp}` (no login needed) |
| `POST /api/setup` | `{password}` -> `{}` and logs in. Only when not set up |
| `POST /api/login` | `{password, code}` -> `{}`; 401 `{error, need_code:true}` if a code is missing |
| `POST /api/logout` | -> `{}` |
| `POST /api/password` | `{old, new}` |
| `POST /api/totp/start` | -> `{secret, url}` |
| `POST /api/totp/confirm` | `{code}` |
| `POST /api/totp/disable` | `{password, code}` |
| `GET /api/overview` | `{silos:[{silo, state}], home_ip, warnings:[string], storage:{name:path}, version}` |
| `GET /api/silos/{slug}` | `{silo, state}` |
| `POST /api/silos` | SiloInput -> `{silo, state}`. Slug fixed at creation |
| `PUT /api/silos/{slug}` | SiloInput -> `{silo, state}` |
| `DELETE /api/silos/{slug}` | `{confirm: slug}`. Containers only, never torrent files |
| `POST /api/silos/{slug}/{action}` | action: `start stop check plugtest accept-address browser-start browser-stop` -> `{state}` (`plugtest` -> `{plug_test}`) |
| `GET /api/silos/{slug}/logs?part=vpn|gate|qbit|browser|cross` | `{logs}` |
| `GET /api/silos/{slug}/torrents` | `{torrents:[Torrent]}` |
| `POST /api/silos/{slug}/torrents` | multipart field `file` (.torrent), optional `category`. Through the guard |
| `POST /api/silos/{slug}/torrents/{hash}/{action}` | action: `pause resume recheck delete`. delete body `{files: bool, force: bool}`; refused with 409 while `owes_seed` unless `force` |
| `GET /api/silos/{slug}/connect` | what to type into other apps: `{guard:{host,port,url_base,user,password}, proxy:{host,port,user,password}}` |
| `GET /api/events?slug=&limit=` | `{events:[Event]}` |
| `POST /api/stop-all` | -> `{}` |
| `GET /api/arr` | `{prowlarr:{url,has_key}, apps:[{id,kind,name,url,has_key}]}` |
| `PUT /api/arr` | `{prowlarr:{url,key}, apps:[{id,kind,name,url,key}]}` kind: sonarr radarr lidarr |
| `GET /api/arr/indexers` | Prowlarr's indexers: `{indexers:[{id,name,enabled,host}]}` |
| `POST /api/arr/audit` | -> `{findings:[{level, where, text, fix:bool}]}` |
| `POST /api/arr/sync` | apply settings -> `{changes:[string], findings:[...]}` |
| `GET /api/cross` | `{silos:[{slug, cross, running, last_run}], results:[{at, slug, name, result}]}` |
| `PUT /api/cross/{slug}` | `core.Cross` |
| `POST /api/cross/{slug}/run` | start a search -> `{}` |
| `GET /api/settings` | `{check_minutes, min_free_gb:{name:int}, browser_idle_minutes}` |
| `PUT /api/settings` | same |
| `/silo/{slug}/browser/*` | reverse proxy (with websockets) to `tim-<slug>-browser:5800`, login required |

SiloInput: `{slug (create only), name, domains[], vpn{}, web{kind,proxy_url,via_vpn}, timezone, lang,
storage[], rules{}, indexers[]}`. Secrets inside it: `vpn` keys containing KEY, PASSWORD or USER, and
`web.proxy_url`. For those, responses carry `""` and `has_vpn:{KEY:true}`, `has_proxy_url`.

Rules the API enforces on save: domains of two silos must not overlap (`spec.DomainsOverlap`); at
most one silo with `web.kind=home`; two silos must not share the same proxy URL or the same VPN
private key + endpoint.

## Manager rules

1. `Start`: helper `network`, wait for gluetun (`GET /v1/vpn/status` running), run checks, and only
   then helper `torrent-start`. Never start torrents before the checks pass.
2. Checks: ask `https://<echo_host>/` (tests: `http://<echo_host>/ip`) through gate:3130 (torrent
   address) and gate:3128 (web address). Fail if either cannot be read, equals the home address
   (except web when kind=home), or equals any address of another silo. Web address must equal
   `PinnedWebIP` once set (pinned automatically on first success; `AcceptAddress` re-pins).
   An unknown home address is a failed check.
3. Any failed check: `torrent-stop` at once, phase `blocked`, alarm event. Retry on the timer;
   go back to running by itself, except after a changed pinned address.
4. `PartState.Broken` on qbit: stop it, re-check, start again.
5. Every cycle: re-apply forced qBittorrent preferences, sync the forwarded port
   (`GET /v1/portforward` on gluetun, fall back to `/v1/openvpn/portforwarded`), audit the
   trackers of all torrents (a torrent with a foreign tracker is paused and raises an alarm),
   refresh stats.
6. Free space under the limit: pause downloading torrents and warn.
7. On controller start: enabled silos are started again; torrents must not run unchecked.

## Working rules for everyone building this

- Only touch the files you own. Do not run `go mod tidy`. Do not add dependencies without saying so.
- Build and test only your own packages (`go test ./internal/yours/`).
- Docker: the names `tim-*` and `timt-*` belong to the main test lab. Use your own prefix and remove
  your containers and networks when done. Never touch containers you did not make.
- No passkeys, passwords or full tracker addresses in logs, errors or events.
- Comments say why, briefly. Text a person reads is plain English.
