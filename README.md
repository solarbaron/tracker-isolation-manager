# Tracker Isolation Manager (TIM)

Every tracker account gets its own sealed box, called a **silo**.
One web page controls them all.

Each silo has its own:

- internet addresses: one for torrents, one for the website (they can be the same)
- torrent client (qBittorrent)
- web browser, with its own cookies
- download folder and passwords

- speed limits, if you want them

Sonarr, Radarr, Lidarr, Prowlarr and cross-seed work with all silos. TIM brings its own
Prowlarr and sets it up by itself.

## The main rule

**If anything breaks, traffic stops.**
It never falls back to your home address, or to another silo's address.

## One account per tracker

TIM is for accounts on *different* trackers. It is not for second accounts on the
same tracker. Nearly every private tracker bans those. Two silos can't have the
same tracker.

Read each tracker's rules first. Some limit VPNs or cross-seeding. Each silo has a
place to write the rules down.

## Quick start

You need Linux, Docker 28 or newer, and a VPN for each silo.

```
sudo git clone https://github.com/solarbaron/tracker-isolation-manager.git /opt/tim/app
cd /opt/tim/app
sudo cp .env.example .env
sudo nano .env
sudo install -d -m 700 /opt/tim/state
sudo install -d -m 700 -o 911 -g 911 /opt/tim/data /opt/tim/prowlarr
sudo docker compose up -d
```

Then open http://127.0.0.1:8420 on the server and choose a password.

This is the short version. [docs/INSTALL.md](docs/INSTALL.md) explains every step.

| Guide | For |
|---|---|
| [INSTALL](docs/INSTALL.md) | Set up, reach the page from outside, update, back up, remove |
| [MIGRATE](docs/MIGRATE.md) | Move torrents you already have, tracker by tracker |
| [TROUBLESHOOTING](docs/TROUBLESHOOTING.md) | Something doesn't work |
| [CONTRACT](docs/CONTRACT.md) | How the parts connect (for developers) |

## Screens

| Screen | What you do there |
|---|---|
| Silos | See every silo: running or stopped, and why. **STOP EVERYTHING** is here too |
| New silo | Tracker, rules, website address, torrent address, tests. Then add the tracker to Prowlarr |
| One silo | Torrents, browser, tracker, speed limits, tests, rules, logs |
| Cross-seed | Find the same files on your other trackers |
| Connections | Prowlarr's state, link Sonarr, Radarr and Lidarr, see all trackers, check them |
| Events | What happened, and every alarm |
| Settings | Password, 2FA, how often to check |

## How it keeps you safe

- **Torrent guard:** it reads the tracker addresses inside every torrent. One wrong
  address, and the torrent is refused.
- **Address check:** torrents start only after both addresses are tested. Your home
  address or another silo's address is never accepted. (One silo of your choice may
  use home for its *website* only.)
- **Gate:** a silo's website traffic can only leave through its gate.
- **Prowlarr has no internet.** It can only leave through a silo, to that silo's tracker.
  A new tracker is first made *off*, and goes on only when all its settings are safe.
- **Pull-the-plug test:** turns the VPN off on purpose and proves nothing gets out.
- **Small helper:** only one tiny program may use Docker. It has no network and knows
  a short, fixed list of actions. The web page has no Docker access.
- **Secrets** are encrypted on disk and kept out of logs.

## What it can't hide

| What could link two accounts | Hidden? |
|---|---|
| Your IP address, from now on | Yes |
| Cookies and logins | Yes |
| DNS, IPv6 and WebRTC leaks | Yes |
| **Your old address in a tracker's logs** | **No** |
| **Same user name, email, payment or inviter** | **No** |
| **Writing style and the times you are active** | **No** |
| **Your VPN or proxy company sees all silos that use it** | **No** |
| Browser fingerprint | Partly. It is still the same computer |
| Cross-seeding the same files at the same time | Partly. There are delays |
| Searching all trackers for the same thing | Partly. Each search waits 0 to 6 seconds |

A VPN address is shared with strangers. One of them may use the same tracker.

**Other companies see a small part too.** TIM tells none of them a name, an account or
what you download.

| Who | What it sees |
|---|---|
| `api.ipify.org` | The exit addresses of **all** silos. Your home address only if one silo's website uses it |
| `checkip.amazonaws.com` | Your home address. Never a silo's |
| The DNS company (Cloudflare) | The site names each silo looks up, from that silo's VPN address |
| GitHub and Docker Hub | Your home address, when TIM and the other programs are downloaded |
| Prowlarr's makers | Your home address, when Prowlarr gets its tracker list. Not which trackers you use |
| Your internet provider | Your VPN servers, and the names of the sites above. No tracker names |

The first two can be changed in `.env`: `TIM_ECHO_HOST` (asked by the silos) and
`TIM_HOME_ECHO_HOST` (asked for your home address).

- They must be two **different** sites. If they are the same, all silos are blocked.
- Write only the name, like `api.ipify.org`. No `https://`.
- Stop all silos before you change `TIM_ECHO_HOST`. Silos that still run restart by
  themselves.
