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

## Not tested

- A real download in Radarr or Lidarr. Only saving and keeping the fixed client was tested there.
- FlareSolverr, SOCKS proxies, and real trackers. A foreign proxy that shares a tag is an alarm.
- The moment after Prowlarr adds a new indexer, before Sync gives it a client. The torrent guard must
  refuse a torrent that reaches the wrong silo.

## Run the test again

`TIM_ARR_PROWLARR=http://… TIM_ARR_SONARR=… TIM_ARR_RADARR=… TIM_ARR_LIDARR=… TIM_ARR_KEY=… go test -v -run TestRealApps ./internal/arr`

Only use throwaway apps: the test changes their settings.
