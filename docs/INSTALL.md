# Install

Every command can be copied as it is. Run them on the server, in this order.

## 1. Check the server

```
sudo docker version --format '{{.Server.Version}}'
sudo docker compose version
ls /dev/net/tun
```

- Docker must be **28 or newer**. Older ones can't cut Prowlarr off completely.
  Debian's own `docker.io` package is too old. Use
  [Docker's packages](https://docs.docker.com/engine/install/debian/).
- `ls` must print `/dev/net/tun`.

## 2. Find your user number

The silos must use the same user as your media files. If your files are in `/tank`:

```
stat -c '%u %g' /tank
```

Two numbers appear, for example `911 911`. If they are `0 0`, look at a folder inside.
The steps below use 911. Change it if yours is different.

## 3. Get the files

```
sudo apt install -y git nano
sudo git clone https://github.com/solarbaron/tracker-isolation-manager.git /opt/tim/app
sudo install -d -m 700 /opt/tim/state
sudo install -d -m 700 -o 911 -g 911 /opt/tim/data /opt/tim/prowlarr
cd /opt/tim/app
sudo cp .env.example .env
sudo nano .env
```

In `.env`, check:

| Line | What to put there |
|---|---|
| `TIM_TANK`, `TIM_MUSIC` | Your two storage folders. They must exist |
| `TIM_UID`, `TIM_GID` | The numbers from step 2 |
| `TZ` | Your time zone |
| `TIM_HOME_SILO` | Leave empty for now |

**Only one storage folder?** In `compose.yml`, remove the block with `TIM_MUSIC` (four
lines: `type`, `source`, `target`, `bind`) and change the `TIM_STORAGE` line to:

```
      TIM_STORAGE: "tank=${TIM_TANK:?}"
```

## 4. Pin the version

This downloads TIM and writes its exact build into `.env`:

```
cd /opt/tim/app
sudo docker pull ghcr.io/solarbaron/tracker-isolation-manager:latest
sudo sed -i "s|^TIM_IMAGE=.*|TIM_IMAGE=$(sudo docker image inspect --format '{{index .RepoDigests 0}}' ghcr.io/solarbaron/tracker-isolation-manager:latest)|" .env
grep TIM_IMAGE .env
```

The last line must end with `@sha256:` and a long code.

If the download says *not found* or *denied*, there is no release yet. See
"Build it yourself" below.

## 5. Make Docker wait for your disks

Skip this if your storage is not a separate disk or pool.

Without it, a missing disk after a reboot looks like an empty folder, and downloads
would go to the system disk. **No container at all starts while `/tank` is missing.**

```
sudo install -d /etc/systemd/system/docker.service.d
printf '[Unit]\nAfter=zfs-mount.service\n[Service]\nExecStartPre=/usr/bin/mountpoint -q /tank\n' | sudo tee /etc/systemd/system/docker.service.d/wait-for-disks.conf
sudo systemctl daemon-reload
mountpoint /tank
```

The last line must say *is a mountpoint*. If it doesn't, undo it:

```
sudo rm /etc/systemd/system/docker.service.d/wait-for-disks.conf
sudo systemctl daemon-reload
```

## 6. Start

```
cd /opt/tim/app
sudo docker compose up -d
sudo docker compose ps
```

After a minute, all four lines must say *Up*, three of them *(healthy)*.

Check that the inner network has no internet. This must print `true`:

```
sudo docker network inspect tim-core --format '{{.Internal}}'
```

This must print an error, not a web page:

```
sudo docker exec tim-prowlarr curl -sS -m 5 https://example.com
```

## 7. Open the page

The page listens only on the server itself. Choose one way in.

**A. SSH tunnel (safest, nothing to set up).** On *your* computer, change the first line:

```
SERVER=you@192.168.1.10
ssh -N -L 8420:127.0.0.1:8420 -L 9697:127.0.0.1:9697 "$SERVER"
```

Leave it open. TIM is at http://127.0.0.1:8420 and Prowlarr at http://127.0.0.1:9697.

**B. Your own VPN.** Put the server's VPN address into `.env`, for example:

```
cd /opt/tim/app
sudo sed -i 's|^TIM_BIND=.*|TIM_BIND=10.8.0.1|' .env
sudo docker compose up -d
```

Then open http://10.8.0.1:8420. The VPN must be up before Docker starts.

**C. A web server with https in front.** Set `TIM_ALLOWED_HOSTS` (the name you type),
`TIM_SECURE_COOKIE=1` and `TIM_TRUSTED_PROXY` in `.env`. Let only your home or VPN in.

**Never** set `TIM_BIND=0.0.0.0` on a server that is open to the internet. Docker's
ports go around most firewalls.

Now choose a password at once: the first visitor sets it. Then turn on **2FA** in Settings.

## 8. Set up Prowlarr

Use TIM's Prowlarr. It is new and empty on purpose: an old one may hold proxies and
links that leak.

1. Open Prowlarr (port 9697) and set a user name and password.
2. Settings → General: copy the API key.
3. In TIM, open **Connections**. Prowlarr's address is `http://prowlarr:9696`. Paste the key.

## 9. Let Sonarr, Radarr and Lidarr join

They keep their own network, and get `tim-core` as a second one.

Add this to their Compose file or Portainer stack. Example for Sonarr:

```yaml
services:
  sonarr:
    networks: [default, tim-core]
    volumes:
      - /tank:/tank
networks:
  tim-core:
    external: true
```

- Mount the storage as **one** folder, with the **same path** (`/tank:/tank`). Two
  separate folders, like `/downloads` and `/tv`, break hardlinks.
- `docker network connect tim-core sonarr` also works, but is lost when the container
  is made again.

Then, in **Connections**:

1. Add each app. Use its container name, for example `http://sonarr:8989`, and its API key.
2. Press **Check**. Read what it finds.
3. Press **Apply settings**.

## 10. Make your first silo

Press **New silo**. Start with the tracker you would mind losing least.

- The short name can't be changed later. Use 2 to 30 small letters, digits or dashes.
- These names are taken: `general`, `core`, `controller`, `helper`, `probe`, `api`,
  `tim`, and anything that ends in `-probe`.
- Run the pull-the-plug test before you add torrents.
- **You already have an account there?** A new address can look like a stolen account.
  Read the rules, and tell staff first if they want that.

**Website from home:** only one silo may do this. Put its short name into `.env` as
`TIM_HOME_SILO` and run `sudo docker compose up -d`.

## Update

Torrents stop during the update and start again after the checks.

1. Make a backup (below).
2. Run:

```
cd /opt/tim/app
sudo git pull
sudo docker pull ghcr.io/solarbaron/tracker-isolation-manager:latest
sudo sed -i "s|^TIM_IMAGE=.*|TIM_IMAGE=$(sudo docker image inspect --format '{{index .RepoDigests 0}}' ghcr.io/solarbaron/tracker-isolation-manager:latest)|" .env
sudo docker compose up -d
```

3. Run the pull-the-plug test of every silo again.

Silos pick up the new version only because the `TIM_IMAGE` line changes. Don't skip it.

## Build it yourself

```
cd /opt/tim/app
TAG=tim:$(date +%Y%m%d-%H%M)
sudo docker build -t "$TAG" .
sudo sed -i "s|^TIM_IMAGE=.*|TIM_IMAGE=$TAG|" .env
sudo docker compose up -d
```

Every build gets a new name. That is how silos notice the update. (You can also remove
the `#` before `build: .` in `compose.yml` and use `docker compose build`.)

## Back up

Everything TIM knows is in `/opt/tim`:

| Folder | Holds |
|---|---|
| `data` | `tim.db` and **`master.key`**. One is useless without the other |
| `state` | Each silo's torrent list, cookies and settings |
| `prowlarr` | Prowlarr's settings |

Copy it while everything is stopped, or the copy may be broken.

1. Press **STOP EVERYTHING** on the page. Wait until every silo is stopped.
2. Run:

```
cd /opt/tim/app
sudo docker compose stop
sudo sh -c 'umask 077; tar -C /opt/tim -czf /root/tim-backup-$(date +%F).tar.gz data state prowlarr app/.env'
sudo docker compose start
```

3. Start your silos again on the page.
4. Copy the file to **another** computer.

The file holds every password. Keep it encrypted or locked away. It does not hold your
downloaded files.

**Put a backup back.** Change the first line:

```
BACKUP=/root/tim-backup-2026-01-31.tar.gz
cd /opt/tim/app
sudo docker compose stop
sudo mv /opt/tim/data /opt/tim/data.old
sudo mv /opt/tim/state /opt/tim/state.old
sudo mv /opt/tim/prowlarr /opt/tim/prowlarr.old
sudo tar -C /opt/tim -xpzf "$BACKUP" data state prowlarr
sudo docker compose start
```

## Remove

1. Delete every silo on the page. This removes containers, **never** your torrent files.
2. Take `tim-core` out of Sonarr, Radarr and Lidarr.
3. Run:

```
cd /opt/tim/app
sudo docker compose down -v
```

Your files stay in `/tank/silos` and `/music/silos`. TIM's own files stay in `/opt/tim`.
Remove them by hand only when you are sure.

## Portainer

You can watch the `tim-` containers there. Don't press *Recreate*, *Duplicate* or
*Update* on them: use TIM's page.
