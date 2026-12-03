# What Prowlarr, Sonarr, Radarr and Lidarr really do

Tested on 2 December 2026 with Prowlarr 3.1.0, Sonarr 4.0.20, Radarr 7.0.3 and Lidarr 3.1.6.

**The test:** Prowlarr and the apps ran on a Docker `--internal` network. Every tracker name on
that network led to a trap that logged each visit. The real test trackers were reachable only
through a logging proxy. So a leak shows up as a visit to the trap. `tcpdump` recorded DNS lookups.

## Short answers

| | Question | Answer |
|---|---|---|
| a | Does the `.torrent` download use the silo's proxy? | **Yes**. With Redirect off, Sonarr never contacts the tracker |
| b | What if an indexer has no tag? | **Danger:** it goes straight to the tracker. A proxy with no tags does nothing |
| c | What if the proxy is down or refuses? | **It fails safely**. No direct visit, no use of the general proxy |
| d | Does the general proxy win over the silo's proxy? | **No**, the silo's proxy wins. The general proxy only catches untagged indexers |
| e | Can each indexer have a fixed client? | **Yes**, in all three apps. A full sync keeps it |
| f | Does Prowlarr look up tracker names itself? | **No**, except when the tracker's certificate is bad |

## a. Downloads and Redirect

| Redirect | Who contacted the tracker | Sonarr looked up its name |
|---|---|---|
| Off | Only the silo's proxy | 0 times |
| On | **Sonarr itself** (trap visit) | Yes |

Tested from a cold start. Prowlarr's search and download used the proxy over http and https.
Real downloads were tested in Sonarr only.

## b. Tags

| Setup | Result |
|---|---|
| No tag, general proxy off | Direct to the tracker |
| Tag that has no proxy | Direct to the tracker |
| No tag, plus a proxy with no tags | Direct to the tracker |
| Own tag, plus a proxy with no tags | Own silo's proxy |
| No tag, general proxy on | General proxy, which refuses trackers |

## c. Broken proxy

Tried: answer 403, answer 502, answer 407, dropped connection, proxy stopped.
The 403 and dropped-connection cases were repeated with a working general proxy.
Searches found nothing, trap visits were 0, and tracker lookups were 0.

Downloads were tested on their own with the proxy stopped, and failed. After a failed search
Prowlarr pauses that indexer for a while.

## d. General proxy

- A tagged indexer used its own proxy while the general one was on.
- "Skip the proxy for these addresses" also affects untagged indexers. With `*.test` on that list,
  an untagged indexer went direct. A tagged one did not.
- Prowlarr reaches an app directly only if the app has a plain name, such as `sonarr`. An app with
  an IP address or a dotted name must be on that list. Sync adds it.

## e. Fixed client per indexer

The client stayed after a normal sync, a full sync, a new priority, a rename, and off and on again.

- **It is lost** if someone deletes the indexer in an app. Prowlarr adds it back with no client.
- **With no client**, Sonarr took turns: silo alpha, then beta, then alpha. This is the dangerous case.
- **If the fixed client is off or deleted**, the download fails. Sonarr does not pick another.

## f. DNS

- Good certificate: 0 lookups of the tracker's name.
- Bad certificate: Prowlarr looks the name up, in every certificate mode. The lookup of an outside
  name failed on the internal network, so this stays on the machine. **Keep Prowlarr on internal
  networks only.**

## Things other parts must know

- **Guard:** an app creates its category and expects to see it in the list straight after. If not,
  it refuses to save the client.
- **Mux:** Prowlarr sends each request once without a login. It expects answer 407, then logs in.
- **Adding a proxy:** with tags, Prowlarr tests it against `prowlarr.servarr.com` and refuses to save,
  even with `forceSave=true`. Creating it without tags and then adding the tag works.
- **Health checks:** Prowlarr also asks `prowlarr.servarr.com` through every silo's proxy now and then.
  A silo refuses, so expect log lines for this.
- **Bulk edit:** it never contacts a tracker or a client. Sync uses it to change tags and on/off.
- **Prowlarr login:** if login is "disabled for local addresses" and "Allowed Hosts" is empty, Prowlarr
  refuses to save any general setting. Audit shows its message.
- **Passwords:** the apps show stored passwords as `********`, and sending that back keeps the old one.
  Sync writes the passwords every time, because it cannot see if they changed.

## The order Sync works in

1. Turn off every indexer that is not safe. If a proxy must be added, turn off all of them for a moment.
2. Set the general proxy, then each silo's tag, proxy and indexers.
3. Read everything back. Turn on only what is safe. Anything else stays off, with an alarm.
4. Give each app its clients and tie each indexer to its own silo's client.

If step 2 fails, unsafe indexers stay off.

## Automatic setup (Prowlarr 3.1.0, tested on 3 December 2026)

The same kind of test, with one difference: the trap also answers DNS. So every name Prowlarr looks
up is logged, and so is every visit.

**A fresh Prowlarr** has no login (`authenticationMethod: none`), a random API key in `config.xml`
(32 characters, 0-9 and a-f) and no list of trackers on disk.

| Question | Answer |
|---|---|
| How is a login set? | `PUT /api/v1/config/host/1` with the whole record: `authenticationMethod: forms`, `authenticationRequired: enabled`, `username`, `password`, and the same password in `passwordConfirmation`. Without the last one: error 400 "Must match Password" |
| Is a restart needed? | **No.** The page asks for the login at once |
| Does the API key keep working? | **Yes** |
| Does a later save change the password? | No. Prowlarr shows the password's hash. Sending the hash back keeps the password |
| How can TIM tell if the login is its own? | Only by logging in: `POST /login`. Right: cookie, and on to `/`. Wrong: on to a page with `loginFailed` |
| Does `analyticsEnabled: false` stop crash reports? | **Not fully.** Set through the API, Prowlarr 3.1.0 still contacts `sentry.servarr.com` when it starts and stops. `PROWLARR__LOG__ANALYTICSENABLED=false` in compose stops it: no lookup, no visit |
| How are all tracker definitions fetched? | Command `IndexerDefinitionUpdate`. One download, through the general proxy, in under a second here |
| How can TIM tell if that failed? | Only from Prowlarr's log. **The command is "completed" even when it failed.** The log line comes a moment later |
| What if the definitions are missing? | When a tracker is added, Prowlarr asks `indexers.prowlarr.com` for **that tracker by name** |
| Does Prowlarr renew them itself? | Yes: at each start and once a day |
| May a tracker be added without them? | TIM refuses. It tries the download once more and then says so |

Before TIM sets the general proxy, Prowlarr looks up its own sites (`servarr.com`, `prowlarr.com`)
and tries to reach them directly. It has no trackers then.

## Adding trackers through Prowlarr's API

Tested with a Cardigann tracker. The silo's proxy was working, slow (6 seconds), answered 403,
answered 502, or dropped the connection. All of it without an app, and then working, slow and 403
with Sonarr 4.0.20.

| Step | Direct visits or lookups | Through the silo's proxy |
|---|---|---|
| List of definitions | 0 | 0 |
| Adding (off, with tag) | 0 | 0 |
| Sync after it | 0 | 0 |
| Turning on, no app | 0 | 0 |
| Turning on, with Sonarr | 0 | Sonarr tries the new tracker |
| Test | 0 | The test itself. It fails cleanly if the proxy is broken |
| Turning off | 0 | 0 |
| Removing | 0 | 0 |

- **All 552 private and semi-private definitions** were added once, switched off, with Sonarr
  connected. Nobody was contacted. Prowlarr only checked its own site through each proxy.
- **Torznab is different.** If an app is connected, Prowlarr asks a Torznab tracker for its
  categories as soon as it is added, even if it is off. That went through the silo's proxy. Still,
  TIM does not offer Torznab, so that adding never contacts anyone. Adding it by hand works.
- Adding a tracker that is off does not check what was filled in. A wrong password shows up in the test.
- TIM only takes an address from Prowlarr's current list. We believe Prowlarr swaps an old address for
  the first one on its list, which may be another site. That was not tested.
- Prowlarr passes a tracker that is off on to Sonarr too. Sync can tie it before it is turned on.
- Cookies of Cardigann trackers are **not** hidden in Prowlarr's answers. TIM never passes them on.
- **A small gap is left.** Prowlarr's list can name a tracker that is newer than its last download (it
  downloads once a day). If that one is added, Prowlarr probably asks for it by name. Not tested.
- A new Prowlarr counts its trackers from 1 again. It never uses a number twice.
- With the proxy stopped, a test took up to 72 seconds. TIM stops waiting after 60.
- TIM's own pause (0-6 seconds before each new connection) is no problem for Prowlarr or Sonarr. The
  test simply took 6 seconds longer.

## Not tested

- Adding trackers with Radarr or Lidarr connected. Adding a tracker whose login shows a picture puzzle.
- A Prowlarr with a login of the kind "Basic", and other versions than 3.1.0.
- A real download in Radarr or Lidarr. Only saving and keeping the fixed client was tested there.
- FlareSolverr, SOCKS proxies, and real trackers. A foreign proxy that shares a tag is an alarm.
- The moment after Prowlarr adds a new indexer, before Sync gives it a client. The torrent guard must
  refuse a torrent that reaches the wrong silo.

## Run the test again

`TIM_ARR_PROWLARR=http://… TIM_ARR_SONARR=… TIM_ARR_RADARR=… TIM_ARR_LIDARR=… TIM_ARR_KEY=… go test -v -run TestRealApps ./internal/arr`

Only use throwaway apps: the test changes their settings.

For the automatic setup and adding trackers: `internal/arr/e2e/run.sh`. It makes a separate Docker
(`test/e2e/box.sh`), starts Prowlarr, Sonarr, the trap and the proxy in it, runs `TestRealProwlarr`,
and removes everything. About 4 minutes. Nothing in it can reach the internet.
