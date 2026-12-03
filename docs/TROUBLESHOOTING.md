# Something doesn't work

Look here first:

```
cd /opt/tim/app
sudo docker compose ps
sudo docker compose logs --tail 50 helper controller
```

Each silo also has **Logs** on its page.

| What you see | Why, and what to do |
|---|---|
| `copy .env.example to .env first` | Do that (INSTALL, step 3) |
| *bind source path does not exist* | A folder in `.env` is missing or misspelled. Make the folders from INSTALL, step 3 |
| *TIM_UID and TIM_GID must not be 0* | Use the numbers of your media user (INSTALL, step 2) |
| Image *not found* or *denied* | There is no public release yet. Use "Build it yourself" in INSTALL |
| Controller restarts, *permission denied* on `/data` | Run `sudo chown -R 911:911 /opt/tim/data` (your own numbers) |
| *isolated* or *gateway mode* error | Docker is older than 28. Update it |
| *network tim-core exists* with other settings | Stop everything that uses it, then `sudo docker network rm tim-core` and start again |
| The page doesn't open | The address is 127.0.0.1 on the **server**. Use the SSH tunnel (INSTALL, step 7) |
| The page refuses the name | Put the name into `TIM_ALLOWED_HOSTS` and run `sudo docker compose up -d` |
| You can't log in behind https | Set `TIM_SECURE_COOKIE=1`. Without https it must be empty |
| *The helper can't be reached* | `sudo docker compose restart helper`. Its user must be the same as the controller's |
| Silo is **Blocked** | A check failed and torrents are off. This is the safe state. Read the reason on its page |
| Blocked: address not known | The VPN is down, or the site that tells addresses is. It tries again by itself |
| *TIM_ECHO_HOST* or *TIM_HOME_ECHO_HOST must be a plain name* | In `.env`, write only the name: `api.ipify.org`, not `https://api.ipify.org/`. Then run `sudo docker compose up -d` |
| Blocked: *asked at the same site* | `TIM_ECHO_HOST` and `TIM_HOME_ECHO_HOST` are the same. Put another site into one of them, or delete both lines. Then run `sudo docker compose up -d` |
| A running silo starts again by itself, *The site ... was changed* | Normal after you changed `TIM_ECHO_HOST`. Next time, stop all silos first |
| Blocked: same address as another silo | Pick another VPN server |
| Blocked: website address changed | Find out why. Only if you know the reason, press *Accept new address* |
| Home address not allowed | Set `TIM_HOME_SILO` to that silo's short name |
| VPN doesn't start | Wrong key or server. Look at the silo's log, part `vpn` |
| Torrents at 0%, *missing files* | The disk isn't mounted. **Don't re-check.** Stop the silo, mount the disk, start again |
| Torrent refused | A tracker in it isn't this silo's. Wrong silo, or a missing domain. Magnet links are always refused |
| Nobody can connect to you | The VPN has no open port. Not every VPN offers one |
| Prowlarr: search fails | Normal if the silo isn't running. Else press **Check** in Connections |
| Prowlarr: a search takes some seconds | Normal. Each silo waits up to 6 seconds, so that your trackers aren't all asked in the same second |
| Connections: Prowlarr is *not ready* | Read the reason there, wait five minutes, press **Set up again** |
| *Prowlarr is not running* | See "Prowlarr is not running" below |
| Prowlarr *has not downloaded its list* of trackers yet | See "Prowlarr has no list yet" below. Until then TIM adds no tracker |
| *Prowlarr's API key could not be read* | Run `sudo chown -R 911:911 /opt/tim/prowlarr` (your own numbers) and `sudo docker compose restart prowlarr` |
| *Prowlarr is set up by itself* doesn't appear | `compose.yml` is old (INSTALL, "From 0.1.1 or older"), or you use another Prowlarr |
| No login for Prowlarr's page is shown | You set your own there. TIM never changes it and doesn't know it |
| Forgot Prowlarr's own login | See "Prowlarr's login" below |
| A tracker is *Waiting* | It is off. Start the silo, and it comes on by itself within a minute or two. Or press **Keep it off** |
| *The silo ... already has number ... in Prowlarr* | Each tracker can be in one silo. In **Connections**, choose *No silo* for it and save. Then choose the right silo |
| *Add tracker*: no address can be chosen | None of its addresses belongs to this silo. Wrong tracker, or a name is missing in the silo's settings |
| *Add tracker*: your tracker isn't in the list | Only private and semi-private ones are shown. Prowlarr must be *Ready* first. *Generic Torznab* is left out on purpose: Prowlarr may contact such a tracker while it is being added |
| Prowlarr's page hangs for 10 seconds, then nothing | Prowlarr isn't running: `sudo docker compose up -d` |
| Downloads are slow | Is a limit set? Silo → settings → **Speed** |
| Prowlarr can't reach the internet | It shouldn't. That's the point |
| Sonarr, Radarr or Lidarr *cannot be reached* | Is it running, and in `tim-core`? Does it have a good address? Short home names like `http://myserver:8989` don't work (INSTALL, step 9) |
| Sonarr can't find `prowlarr` or `tim` | Sonarr isn't in `tim-core` (INSTALL, step 9) |
| Sonarr can't link the file, or copies it | The folder has another path in Sonarr, or is two mounts (INSTALL, step 9) |
| Cross-seed can't link | The two folders are on different disks or datasets |
| After a reboot nothing starts | If you did INSTALL, step 5: the disk is missing. Check `mountpoint /tank` |

**Forgot the password?** There is no reset that keeps your data safe from others.
Put a backup back, or start with an empty `data` folder. The torrent files are not touched.

**Prowlarr is not running.** Start it:

```
cd /opt/tim/app
sudo docker compose up -d prowlarr
sleep 60
sudo docker compose ps prowlarr
```

It must say *(healthy)*. If not, `sudo docker compose logs --tail 30 prowlarr` shows why.
TIM goes on by itself within five minutes, or press **Set up again**. Torrents are not
affected.

Until then, TIM sends Prowlarr nothing. Another machine in your home could have the name
`prowlarr`, and it must never get Prowlarr's key.

**Prowlarr has no list yet.** Wait: TIM tries again by itself. It adds no tracker before
Prowlarr has its whole list. Without it, Prowlarr would ask its makers for your tracker **by
name**, from your home address. If it takes more than ten minutes:

1. Press **Set up again** in Connections, and read the reason.
2. Do you block sites? Allow `indexers.prowlarr.com`.
3. Is the disk full? `df -h /opt/tim`
4. Is Prowlarr's folder writable? `sudo chown -R 911:911 /opt/tim/prowlarr` (your own numbers)

**Prowlarr's login.** If you forgot a login that you made yourself, this takes it away.
TIM then makes a new one and shows it in **Connections**:

```
cd /opt/tim/app
sudo docker compose stop prowlarr
sudo sed -i -E 's|<AuthenticationMethod>[^<]*|<AuthenticationMethod>None|' /opt/tim/prowlarr/config.xml
sudo docker compose start prowlarr
```

**Not sure if something leaks?** Press **STOP EVERYTHING** first. If the page doesn't work:

```
sudo docker ps -q --filter name=^tim- | xargs -r sudo docker stop
```

Before you ask for help with a log, remove addresses, keys and tracker names from it.
