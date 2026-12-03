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
`TIM_HOME_IP` (a fixed home address, so it is not asked for), `TIM_HOME_ECHO_HOST` (the site asked
for the home address, default `checkip.amazonaws.com`, never the site the silos ask. It must be a
plain name, or `tim serve` refuses to start),
`TIM_PROWLARR_DIR` (Prowlarr's own folder, read-only. Unset = no automatic setup),
`TIM_PROWLARR_URL` (default `http://prowlarr:9696`), `TIM_TRUSTED_PROXY` (CIDRs whose
`X-Forwarded-For` is believed), `TIM_SECURE_COOKIE` (`1` behind https), `TIM_TEST_MODE` (tests only,
same value as for the helper: no random pauses).

Names without a dot (gates, browsers, `prowlarr`, `sonarr`) are dialed with `internal/netname`, which
adds a dot at the end. Without it the home network's search domain could be added to them. A gate or
browser that is not up is not dialed at all, because Docker passes unknown names on to the home DNS.

## Packages and owners

| Package | Exposes |
|---|---|
| `internal/store` | `Open(dir string) (*DB, error)`; `*DB` implements `core.Store` and `core.Auth` |
| `internal/qbit` | `New(baseURL, user, pass string, hc *http.Client) *Client`: small qBittorrent 5.x Web API client. `List`, `Transfer`, `Add(torrent []byte, opts)`, `Delete`, `Pause`, `Resume`, `Recheck`, `Trackers(hash)`, `Prefs`, `SetPrefs`, `SetPort`, `Version` |
| `internal/guard` | `CheckTorrent`, `CheckTrackerURL`, and `NewServer(store core.Store, target func(slug) (baseURL, user, pass string), o Options) http.Handler` for port 8421. `Options.Up` says whether a silo is there to be asked |
| `internal/egress` | `NewMux(store core.Store, ...) http.Handler` for port 8422 |
| `internal/arr` | `Prowlarr`, `App` (Sonarr/Radarr/Lidarr) clients, `Sync`/`Audit`, `Setup` of Prowlarr itself, and its trackers (`AddTracker` and others) |
| `internal/netname` | `Dial`: dials a plain container name without the home network's search domain |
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
| `POST /api/silos/{slug}/trackers` | `{definition,name,url,fields:{name:value}}` -> `{tracker, findings:[Finding], enabled:bool, note}`. Adds a tracker to Prowlarr, off, then turns it on if the silo is running. If not, it waits for the silo |
| `POST /api/silos/{slug}/trackers/{id}/{action}` | action: `enable disable test` -> `{tracker}`. `enable` and `test` need a running silo (409). `disable` also works if two silos list the number |
| `DELETE /api/silos/{slug}/trackers/{id}` | -> `{}`. Removes it in Prowlarr and from the silo. If the number leads to another silo's tracker, it is only removed from this silo |
| `GET /api/silos/{slug}/connect` | what to type into other apps: `{guard:{host,port,url_base,user,password}, proxy:{host,port,user,password}}` |
| `GET /api/events?slug=&limit=` | `{events:[Event]}` |
| `POST /api/stop-all` | -> `{}` |
| `GET /api/arr` | `{prowlarr:{url,has_key,auto,can_auto}, apps:[{id,kind,name,url,has_key}]}`. `can_auto`: with an empty address, TIM uses its own Prowlarr |
| `PUT /api/arr` | `{prowlarr:{url,key}, apps:[{id,kind,name,url,key}]}` kind: sonarr radarr lidarr |
| `GET /api/arr/indexers` | Prowlarr's indexers: `{indexers:[{id,name,enabled,host}]}` |
| `POST /api/arr/audit` | -> `{findings:[{level, where, text, fix:bool}]}` |
| `POST /api/arr/sync` | apply settings -> `{changes:[string], findings:[...]}` |
| `GET /api/prowlarr` | `{auto, ready, problem, page_user, page_pass, own_login}`. The password is only there if TIM made the login |
| `POST /api/prowlarr/setup` | set it up now -> `{changes:[string], problem}`. 409 if the person uses another Prowlarr |
| `GET /api/trackers` | every tracker in Prowlarr: `{trackers:[{id,name,slug,definition,url,enabled,problem,waiting}]}`. `waiting`: it is off, and is turned on when its silo runs. `disable` stops that |
| `GET /api/trackers/definitions` | what can be added: `{definitions:[{id,name,privacy,language,description,urls}]}` |
| `GET /api/trackers/definitions/{id}` | `{definition, fields:[{name,label,help,type,advanced,secret,value,options}]}`. type: `text password checkbox select number info`. A secret is never filled in |
| `GET /api/cross` | `{silos:[{slug, cross, running, last_run}], results:[{at, slug, name, result}]}` |
| `PUT /api/cross/{slug}` | `core.Cross` |
| `POST /api/cross/{slug}/run` | start a search -> `{}` |
| `GET /api/settings` | `{check_minutes, min_free_gb:{name:int}, browser_idle_minutes}` |
| `PUT /api/settings` | same |
| `/silo/{slug}/browser/*` | reverse proxy (with websockets) to `tim-<slug>-browser:5800`, login required |

SiloInput: `{slug (create only), name, domains[], vpn{}, web{kind,proxy_url,via_vpn}, timezone, lang,
storage[], rules{}, indexers[], limits{down_kib,up_kib}}`. Secrets inside it: `vpn` keys containing KEY, PASSWORD or USER, and
`web.proxy_url`. For those, responses carry `""` and `has_vpn:{KEY:true}`, `has_proxy_url`.
What is left out on PUT stays. `limits` are KiB per second, 0 = no limit, at most `core.MaxLimit`.
If only the limits changed, `Manager.Apply` is not called: the manager sees it in `Update`.

While a silo is not running, calls about its torrents and its browser are refused (409, 502) without
dialing anything.

Rules the API enforces on save: domains of two silos must not overlap (`spec.DomainsOverlap`); at
most one silo with `web.kind=home`; two silos must not share the same proxy URL or the same VPN
private key + endpoint. A number in `indexers` that another silo lists cannot be added. One that both
silos list already stays, so that an old database can still be changed.

## Prowlarr by itself

Automatic if `TIM_PROWLARR_DIR` is set and the stored Prowlarr is empty or `TIM_PROWLARR_URL`. Another
Prowlarr that a person entered is never touched by it.

- `api.Server.Run` sets it up at start, then every 5 minutes, sooner after a failure, and right after
  silos or settings change: read the API key from the folder, store it, `arr.Setup`. If the key cannot
  be read, the stored one stays and `GET /api/prowlarr` says why.
- `arr.Setup` never turns a tracker on. Everything that changes Prowlarr holds one lock
  (`arrApps.one` in `cmd/tim/arr.go`).
- **TIM's own Prowlarr is only reached inside `tim-core`.**
  - Why: while `tim-prowlarr` is stopped, Docker asks the home DNS for `prowlarr`. Another machine may
    have that name. It must not get the key and passwords.
  - How: every call to it uses its own HTTP client (`coreHTTP` in `cmd/tim/arr.go`). It connects only to
    addresses in the network that holds TIM's own `tim-core` address. If that is not known, it connects
    to nothing. It never follows a redirect. Cross-seed gets the key only while Prowlarr answers.
  - Which address is TIM's own: same scheme, host (any case, with or without a final dot) and port as
    `TIM_PROWLARR_URL`. With an old compose.yml (no `TIM_PROWLARR_DIR`): the plain host `prowlarr`.
  - While Prowlarr is stopped, the page shows "Prowlarr is not running."
  - The DNS question stays inside too: with `dns_opt: ["ndots:1"]` on the controller in compose.yml,
    Docker passes no name without a dot on to the home DNS (tested with Docker 29). Container names,
    full names and numbers still work. With an old compose.yml the question goes out, and nothing else.
- **Answers from Prowlarr and the apps are limited** (`internal/arr/client.go`). Too much is an error:
  "Prowlarr's answer is too large".
  - 8 MiB and 200,000 JSON values, shared by all lists loaded together. 2,000 records per list.
  - The list of all definitions: 32 MiB and 4,000 definitions. Their names, descriptions and addresses
    together: 2 MiB. Odd addresses (not http or https, or with signs like `<` or `&`) are left out.
  - One read for the page at a time. An answer to the page has at most 4 MiB, and its size is counted
    before it is built.
- **Adding waits for the definitions.** `AddTracker` refuses until all definitions were downloaded for
  this API key. TIM first tries the download once, for at most a minute. This is the same for a
  Prowlarr that a person entered. There, TIM sets the general proxy before the download.
- **Old numbers.** A new Prowlarr counts its trackers from 1 again. If a number is new in Prowlarr but
  another silo still lists it, it is taken from that silo first. Then the right silo gets it.
- **Unclear answers.** If Prowlarr answers a new tracker with anything but a clear "no" (400, 401, 403,
  404), TIM looks for the new tracker and removes it again.
- Settings: `prowlarr.login` (the login TIM made, and whether Prowlarr uses it),
  `prowlarr.definitions` (a hash of the key whose definitions were updated), `trackers.wanted`
  (trackers to turn on once their silo runs, with a hash of the key they belong to). A tracker that a
  person turns off leaves that list. With another key the whole list is dropped: there the numbers mean
  other trackers.

## Manager rules

1. `Start`: helper `network`, wait for gluetun (`GET /v1/vpn/status` running), run checks, and only
   then helper `torrent-start`. Never start torrents before the checks pass.
2. Checks: ask `https://<echo_host>/` (tests: `http://<echo_host>/ip`) through gate:3130 (torrent
   address) and gate:3128 (web address). Fail if either cannot be read, equals the home address
   (except web when kind=home), or equals any address of another silo. Web address must equal
   `PinnedWebIP` once set (pinned automatically on first success; `AcceptAddress` re-pins).
   An unknown home address is a failed check. It is asked at another site than the silos'
   addresses, and not at the same moment.
3. Any failed check: `torrent-stop` at once, phase `blocked`, alarm event. Retry on the timer;
   go back to running by itself, except after a changed pinned address.
4. `PartState.Broken` on qbit: stop it, re-check, start again.
5. Every cycle: re-apply forced qBittorrent preferences, sync the forwarded port
   (`GET /v1/portforward` on gluetun, fall back to `/v1/openvpn/portforwarded`), audit the
   trackers of all torrents (a torrent with a foreign tracker is paused and raises an alarm),
   refresh stats.
6. Free space under the limit: pause downloading torrents and warn.
7. On controller start: enabled silos are started again; torrents must not run unchecked.
8. Speed limits (`Silo.Limits`): set before torrents run, put back every cycle, and set at once when
   `Update` changes them. They are no safety matter: no alarm and no check fails because of them.

## Working rules for everyone building this

- Only touch the files you own. Do not run `go mod tidy`. Do not add dependencies without saying so.
- Build and test only your own packages (`go test ./internal/yours/`).
- Docker: the names `tim-*` and `timt-*` belong to the main test lab. Use your own prefix and remove
  your containers and networks when done. Never touch containers you did not make.
- No passkeys, passwords or full tracker addresses in logs, errors or events.
- Comments say why, briefly. Text a person reads is plain English.
