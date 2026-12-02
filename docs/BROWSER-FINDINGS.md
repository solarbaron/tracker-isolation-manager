# Silo browser: what we tested and found

Tested on 2026-12-02 with real containers: `jlesage/firefox:v26.11.3` (Alpine, Firefox 160),
Docker 29.9, gate from `tim:dev` with web exit `home`.

## Must fix outside browser.go

1. **A hacked browser could attack the controller's web page.** The viewer is served from the
   controller's own address. nginx in the container runs as the same user as Firefox, so a hacked
   Firefox could replace it and send its own script to the person's browser. That script could
   call `/api` for every silo. (Reasoned from the process list, not exploited.)
   Fix: serve a trusted copy of the viewer's files and pass on only `websockify`, or use a
   separate address for the viewer.
2. **The viewer's WebSocket accepts any `Origin`.** Tested: `Origin: https://evil.example` was
   connected. The controller must check login and `Origin` on this GET request too.
3. **Wire `takeDownloads(slug)`** as a helper action. Run every file through the guard.

## Start-up

- The old settings did not start. The image's nginx file carries `cap_net_bind_service`, and Linux
  refuses to run it without that capability. Added `NET_BIND_SERVICE`.
- Each other capability was removed in turn, and each one is needed. `FOWNER` is needed only from
  the second start on.

  | Removed | What fails |
  |---|---|
  | CHOWN | `chown: /etc/shadow` |
  | SETUID, SETGID | `setuid`, `setgroups` for dbus |
  | DAC_OVERRIDE | `mkdir /config/var` |
  | FOWNER | `chmod /config/var/tmp` on the second start |
  | KILL | dbus start-up, web view never opens |
  | NET_BIND_SERVICE | nginx |

- `no-new-privileges` works. Use after 4 minutes: about 400 MB and 255 processes and threads
  (limits: 4 GB, 1500).
- Firefox logs that it cannot create user namespaces (Docker's default filter forbids it), so that
  layer of its sandbox is missing.

## Firefox policies

- Both `/etc/firefox/policies/policies.json` and `/usr/lib/firefox/distribution/policies.json`
  work. Firefox looks in `/etc` first, so only that one is mounted now.
- Read back from the running Firefox: 32 of 32 policies active; all our preferences locked.
- Removed `DisablePocket` (Firefox 160 has no code for it) and `geo.enabled=false` (makes the
  browser unusual; the location permission is blocked instead).
- Added: no add-ons (an add-on may send requests past the proxy), no Mozilla VPN, no
  `about:config`, no proxy bypass, no AI or translation downloads.
- Changing the policies now recreates the container.

## Network

Recorded with tcpdump inside the browser's own network.

- 4 minutes idle: only gate:3128, one DNS question (`gate`, answered inside Docker) and nginx's
  own start-up check. Nothing else left. DHCP packets seen came from the host's network card.
- Recording began right after the container started and before Firefox did.
- Firefox itself asked the gate for three Mozilla hosts (`firefox.settings.services`,
  `firefox-settings-attachments.cdn`, `content-signature-2.cdn`). These are remote settings, which
  carry the list of revoked certificates. Kept on. No telemetry, update, push, region, captive
  portal, connectivity or safebrowsing request was seen in that time.
- A page tried fetch, image, WebSocket, WebTransport, beacon, DNS prefetch and preconnect. Those
  that sent anything went to the gate. `RTCPeerConnection` does not exist.
- `localhost`, `127.0.0.1`, `[::1]`, `gate`, `browser`, `pc`, `tim-controller`, private addresses,
  `169.254.169.254` and `127.0.0.1.nip.io`: all refused by the gate. Plain http: not loaded.
- Outside names do not resolve (`SERVFAIL`). There is no default route. IPv6 is off.
- A first recording missed the last second because tcpdump was stopped too soon. The results above
  come from the repeat.

Limit: a program in the browser container that ignores the proxy can still open the gate's other
ports (3129, 3130, 8080, 8000). They need a key or a login. The controller is on this network too.

## Looks (fingerprint)

User agent `X11; Linux x86_64; rv:160.0 ... Firefox/160.0`. With `de_DE` and `Europe/Berlin`:
header `accept-language: de,en-US;q=0.9,en;q=0.8`, page time zone `Europe/Berlin`. Screen
1920x1080. `resistFingerprinting` is off. The menus stay English (no language pack).

Less ordinary, and the same in every silo: few fonts, `llvmpipe` graphics, no WebRTC. A tracker
could notice this; two trackers comparing notes could too.

## Web view (port 5800)

- Works under `/silo/<slug>/browser/`. Tested in a second Firefox through a Go reverse proxy:
  connected and showed the page.
- Needed: strip the prefix before passing on; pass the WebSocket upgrade for `websockify` with
  sub-protocol `binary` (without it: 400). Redirect the address without a slash to the one with it.
- Do not send the controller's cookie on. Answer 404 for `service-worker.js`, so that a hacked
  browser cannot leave a script behind in the person's browser. The viewer still works (tested).
- The container has no login of its own switched on, and no option to trust one address. Its
  built-in login needs a cookie and its own https or an override. Not used.
- Who can open 5800: containers on the link network only. Other networks: no answer. On a network
  without `gateway_mode_ipv4=isolated` the host could open it, and the browser could reach host
  services; with it (the project's current setting) neither works. Members are gate, controller
  and browser; the gate refuses private names. That is enough against other containers.
- Off: file manager, terminal, notifications, audio, microphone (their paths answer 404), VNC port
  5900, and automatic clipboard copying, which would hand the person's clipboard to each silo they
  open. The manual clipboard box is kept in the viewer's code; not tried by hand.

## .torrent downloads

- A click saves straight to `/config/downloads`, with no question asked. Tested with a Debian
  torrent and a file made by a page.
- `takeDownloads(slug)` returns `*.torrent` files (name, base64) and deletes them. It opens each
  folder by handle and follows no links. It takes plain files with one name only, 1 byte to 10 MB,
  at most 50 files and 20 MB per call. The rest waits for the next call.
- Run as root on a real folder with traps planted by the browser's user (links to `/etc/shadow` and
  another file, a fifo, a hard link, the whole folder swapped for a link to `/etc`): only the two
  real files came out, checksum equal, nothing else touched.
- A file is deleted before the answer is sent. If the answer is lost, the person downloads again.
