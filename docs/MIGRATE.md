# Move your torrents

Move **one tracker at a time**. Start with the one you would mind losing least.

**The rule: link, check, then remove the old name.**
The files get a second name (a *hardlink*) in the silo's folder. This uses no extra
space. The old name stays until the silo has proved that it works.

**Never press "delete files" in the old client.** Not once.

## What to know first

- A silo can't erase the past. The tracker has your old address in its logs.
- Moving to a new address can look like a stolen account. Read the rules, and tell staff
  first if they want that.
- Torrents that still owe seed time: keep the break short.
- Don't use "Set location" in qBittorrent. It really moves the files.
- Library hardlinks keep working. **Symlinks would break.**

## Part 1: once, before the first tracker

### 1. Check the disks

For a ZFS pool called `tank`:

```
sudo zpool scrub tank
zpool status tank
```

The second command shows the progress. A big pool takes a day.
**Go on only if it ends with 0 errors.** Check every disk too:

```
sudo apt install -y smartmontools
for d in /dev/sd?; do echo "== $d"; sudo smartctl -H "$d" | grep -iE 'result|status'; done
```

### 2. Open a root shell and check your old client

Everything below runs as root. Change the second line if your old client has another
name (`docker ps` shows it).

```
sudo -i
OLD=qbittorrent
docker exec "$OLD" ls /config/qBittorrent/BT_backup | wc -l
```

About two files per torrent must be there. If it says almost none, but the old client
has torrents, look in the old client: Options → Advanced → *Resume data storage type*.
Set it to *Fastresume files* and restart it.

### 3. Copy the small important things to another computer

Stop the old client first, or the copy may be broken.

```
install -d -m 700 /root/move
docker stop -t 120 "$OLD"
docker cp "$OLD":/config/qBittorrent/BT_backup /root/move/BT_backup.first
docker start "$OLD"
```

Copy `/root/move` away. Also copy the settings folders of Sonarr, Radarr, Lidarr,
Jackett, Prowlarr and autobrr. These files hold passkeys and logins: keep them private.

### 4. Find out how the old client sees your folders

```
docker inspect --format '{{range .Mounts}}{{.Destination}}={{.Source}}{{println}}{{end}}' "$OLD"
```

Left is what the old client sees, right is the real folder. If they differ for your
downloads (for example `/downloads=/tank/downloads`), put that into `MAP`. If both are
the same, use `MAP=""`.

```
MAP="--map /downloads=/tank/downloads"
TOOL=/opt/tim/app/scripts/split_fastresume.py
python3 -I "$TOOL" list /root/move/BT_backup.first $MAP
```

This only reads. It shows how many torrents each tracker has, and never shows a passkey.
Every folder must be found. *NOT FOUND* means `MAP` is wrong.

### 5. Free up space, then make a snapshot

Delete what you don't need **first**. While a snapshot exists, deleting frees no space.

```
zfs snapshot tank@before-move
```

A snapshot helps against mistakes. It does **not** help if disks fail. Folders that are
not on ZFS (ext4, for example) get no snapshot: move those last.

## Part 2: for every tracker

### 1. Turn the tracker off everywhere

- **Jackett:** delete the tracker there.
- **Old Prowlarr:** disable the indexer.
- **autobrr:** turn off the indexer, its filters **and its IRC network**.
- **Sonarr, Radarr, Lidarr:** remove the old indexer.
- Anything else that logs in there: cross-seed, scripts, your normal browser.

### 2. Stop its torrents in the old client

In the old client, click the tracker on the left. Select all. Press **Stop** (or Pause).

### 3. Make the silo

On TIM's page: **New silo**. Let it start once, so that it makes its folders. All checks
and the pull-the-plug test must pass. Log in to the tracker with the silo's browser.
If the tracker allows it, change the password there.

A new passkey makes the saved torrents stop working. Ask for one only if you will add
all torrents again.

Then press **Stop** on the silo. The next steps need it to be stopped.

### 4. Copy the old state again

In the root shell. If you opened a new one, first repeat the `OLD=`, `MAP=` and `TOOL=`
lines. Then change the first two lines here:

```
SLUG=alpha
HOST=tracker.example.org
docker stop -t 120 "$OLD"
docker cp "$OLD":/config/qBittorrent/BT_backup "/root/move/BT_backup.$SLUG"
```

`SLUG` is the silo's short name. `HOST` is the tracker's name from `list`. Subdomains
count too.

### 5. Try it without changing anything

```
python3 -I "$TOOL" split "/root/move/BT_backup.$SLUG" --host "$HOST" --to "/tank/silos/$SLUG/torrents" --out "/root/move/out.$SLUG" $MAP
```

Read what it says. "Left out" is normal for a few. It leaves out everything that isn't
safe:

| It says | What to do |
|---|---|
| not finished | Finish it first, or add it again in the silo |
| also uses another tracker | Decide which silo gets it. TIM never allows both |
| only some of its files were chosen | Leave it for the end, add it again in the silo |
| another disk or dataset | Run it again with the right `--to`. See "Music" below |
| different file is already there | Run it for that old folder alone: add `--from /tank/downloads/second` and use `--to "/tank/silos/$SLUG/torrents/second"` (make that folder first, owned by 911) |
| not readable | Look at it by hand |

### 6. Do it

```
python3 -I "$TOOL" split "/root/move/BT_backup.$SLUG" --host "$HOST" --to "/tank/silos/$SLUG/torrents" --out "/root/move/out.$SLUG" $MAP --owner 911:911 --apply
```

It makes hardlinks and copies of the saved state with the new folder. It never deletes or
overwrites anything. You can run it again.

### 7. Give the saved state to the silo

First line: this must print **nothing**. If it prints something, stop the silo.

```
docker ps --quiet --filter "name=^tim-$SLUG-qbit$"
install -d -o 911 -g 911 "/opt/tim/state/$SLUG/qbit/qBittorrent/BT_backup"
cp -n -p "/root/move/out.$SLUG"/* "/opt/tim/state/$SLUG/qbit/qBittorrent/BT_backup/"
```

### 8. Take them out of the old client

```
docker start "$OLD"
```

In the old client: click the tracker, select the torrents that moved, **Remove**.
**"Also delete the files" must be OFF.** The "left out" ones stay.

### 9. Start the silo and check

1. Press **Start** on the silo. Its torrents appear, all stopped, at 100%.
2. Press **re-check** on 10 of them. **All must reach 100%.** If one fails, stop and look.
3. Start 20 torrents. Wait ten minutes. Look at the tracker's website: it must show the
   silo's address only.
4. Start the rest, 50 at a time. Hundreds at once look odd.

Don't re-check everything. Reading all the data could take days.

### 10. Connect the search

Connections must say **Ready** first.

1. On the silo's tab **Tracker**, press **Add tracker**. Pick it, fill in the form.
   TIM ties it to this silo before it is turned on.
2. Press **Test** there.
3. Try one search and one download.

**Is it in TIM's Prowlarr already?** Then don't add it twice. In **Connections**, choose
its silo, press **Save choices**, then **Apply settings**.

**Want a slow start?** Set a speed limit: the silo's settings → **Speed**.

## Part 3: after a week

Only when the silo works well. This shows which old names can go, and only reads:

```
docker stop -t 120 "$OLD"
docker cp "$OLD":/config/qBittorrent/BT_backup "/root/move/BT_backup.after.$SLUG"
docker start "$OLD"
python3 -I "$TOOL" oldnames "/root/move/BT_backup.after.$SLUG" /tank/downloads --silo "/tank/silos/$SLUG/torrents" $MAP --out "/root/move/old.$SLUG"
tr '\0' '\n' < "/root/move/old.$SLUG" | less
```

> **Use this only on old download folders, never on a library folder** (your films, your
> music). Library files are second names too, so they would be listed, and you would
> remove your own library.

It lists a name only if the silo has the same file and no torrent in the old client uses
it. Read the list. If it is right, this removes those names:

```
xargs -r -0 -a "/root/move/old.$SLUG" rm -v --
```

This frees no space: the silo still has the files. A file is gone only when **every**
name is gone.

After the last tracker:

```
zfs destroy tank@before-move
```

Then shut down Jackett and the old client. Keep their settings for a month.

## Something went wrong?

Nothing is lost: the old names are still there. Until you remove them, you can go back.

1. Stop the silo on the page.
2. Put the old state back:

```
docker stop -t 120 "$OLD"
install -d /root/move/back
for f in "/root/move/out.$SLUG"/*; do cp -n "/root/move/BT_backup.$SLUG/${f##*/}" /root/move/back/; done
docker cp /root/move/back/. "$OLD":/config/qBittorrent/BT_backup/
docker start "$OLD"
```

3. Before you use the old client with that tracker again, remember: it shows the old
   address.

## Music, or any second disk

Hardlinks can't cross disks or ZFS datasets. Files on `/music` need a folder on `/music`.

1. Give the silo the second storage too (silo → settings).
2. Let it start once, so that it makes `/music/silos/` and its own folder. Stop it.
3. Run steps 5 and 6 a second time with the other folder:

```
python3 -I "$TOOL" split "/root/move/BT_backup.$SLUG" --host "$HOST" --to "/music/silos/$SLUG/torrents" --out "/root/move/out.$SLUG" $MAP --from /music
```

- On ext4 there is no snapshot. Move these last, and slowly.
- If it is also the system disk, keep plenty of space free. A full system disk stops the
  whole server.

## Soulseek (slskd, Nicotine+)

Files shared under a Soulseek name can be matched to the same files on a tracker. So:

- Don't share any silo folder or seeding folder there.
- Give it its own exit, never a silo's.
- Don't reuse a tracker user name.
