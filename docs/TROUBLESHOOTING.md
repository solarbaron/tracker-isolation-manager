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
| Blocked: same address as another silo | Pick another VPN server |
| Blocked: website address changed | Find out why. Only if you know the reason, press *Accept new address* |
| Home address not allowed | Set `TIM_HOME_SILO` to that silo's short name |
| VPN doesn't start | Wrong key or server. Look at the silo's log, part `vpn` |
| Torrents at 0%, *missing files* | The disk isn't mounted. **Don't re-check.** Stop the silo, mount the disk, start again |
| Torrent refused | A tracker in it isn't this silo's. Wrong silo, or a missing domain. Magnet links are always refused |
| Nobody can connect to you | The VPN has no open port. Not every VPN offers one |
| Prowlarr: search fails | Normal if the silo isn't running. Else press **Check** in Connections |
| Prowlarr can't reach the internet | It shouldn't. That's the point |
| Sonarr can't find `prowlarr` or `tim` | Sonarr isn't in `tim-core` (INSTALL, step 9) |
| Sonarr can't link the file, or copies it | The folder has another path in Sonarr, or is two mounts (INSTALL, step 9) |
| Cross-seed can't link | The two folders are on different disks or datasets |
| After a reboot nothing starts | If you did INSTALL, step 5: the disk is missing. Check `mountpoint /tank` |

**Forgot the password?** There is no reset that keeps your data safe from others.
Put a backup back, or start with an empty `data` folder. The torrent files are not touched.

**Not sure if something leaks?** Press **STOP EVERYTHING** first. If the page doesn't work:

```
sudo docker ps -q --filter name=^tim- | xargs -r sudo docker stop
```

Before you ask for help with a log, remove addresses, keys and tracker names from it.
