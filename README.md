<picture>
  <source media="(prefers-color-scheme: dark)" srcset="logo/stackmove-logo-dark.png">
  <img src="logo/stackmove-logo-light.png" alt="stackmove" width="420">
</picture>

Move your Docker Compose stacks, with all of their data, to a new server.

stackmove finds every stack and everything it stores, copies it while your apps keep running, then switches over when you say so. If something goes wrong, one button starts everything on the old server again.

It can also pack everything into one file to carry across, move a volume to a bigger drive, and clear out what you don't use.

It's one program with a step-by-step page. There is nothing to set up on the new server except Docker, rsync and one pasted line.

![stackmove on a desktop and a phone, with half the stacks moved to the new server](docs/overview.png)

> **Early version.** Test it with one or two small stacks first, and have a backup of anything you can't replace.

## Get started

On the **old** server:

```sh
curl -fL -o stackmove https://github.com/mstras/stackmove/releases/latest/download/stackmove-linux-amd64
chmod +x stackmove
sudo ./stackmove
```

Use `stackmove-linux-arm64` on a Raspberry Pi or other ARM server. Open the link it prints on any device on your network, and follow the page.

To see it first without touching anything, run `./stackmove --demo`. To build it yourself, install Go and run `go build .` in this folder.

## What you can do

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/start-dark.png">
  <img src="docs/start-light.png" alt="The first page: move to a new server, pack into one file, unpack a file here, move storage, or clear out what you don't use">
</picture>

- **[Move to a new server](#move-to-a-new-server)** when both servers are on
- **[Pack into one file, and unpack it](#pack-into-one-file)** when they can't reach each other, or as a backup
- **[Move storage](#move-storage)** when a drive fills up
- **[Clear out what you don't use](#clear-out-what-you-dont-use)** before a move, or to free up space

## Move to a new server

These screenshots use sample data.

### 1. Look

Finds your stacks and their data, and tells you about anything unusual. This only reads.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/look-dark.png">
  <img src="docs/look-light.png" alt="The first page, showing 14 stacks that can move">
</picture>

### 2. Connect

Paste one line on the new server, then type its address. If Docker or rsync is missing there, the page gives you the command to install it.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/connect-dark.png">
  <img src="docs/connect-light.png" alt="Connecting the new server">
</picture>

### 3. Choose

Pick what moves, and rename folders on the way if you like.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/choose-dark.png">
  <img src="docs/choose-light.png" alt="Choosing stacks, and where each folder goes">
</picture>

### 4. Copy

The long part. Your apps stay up, and you can stop and continue.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/copy-dark.png">
  <img src="docs/copy-light.png" alt="Copying data while the apps keep running">
</picture>

### 5. Switch

Your apps stop, the last changes copy across, and the apps start on the new server.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/moving-dark.png">
  <img src="docs/moving-light.png" alt="Half the stacks have started on the new server">
</picture>

Then check a few apps, and either finish or go back.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/done-dark.png">
  <img src="docs/done-light.png" alt="All stacks running on the new server, with what to do next">
</picture>

### On a phone

![Four stackmove pages on a phone, in light and dark mode](docs/phone.png)

## Pack into one file

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/packed-dark.png">
  <img src="docs/packed-light.png" alt="14 stacks packed into one 61 GB file">
</picture>

1. On the old server, choose **Pack into one file**. Save it to a USB drive, or download it from the page.
2. On the new server, run stackmove and choose **Unpack a file here**. You can pick stacks and rename folders, as in a normal move.

- **Set a password.** The file contains everything, including your apps' passwords. There's no way to open a locked file without it.
- **Each app is off only while its own data is packed.** Tick "Leave the apps off afterwards" if you're moving for good.
- **The file is checked** after packing and again while unpacking. If it's damaged, nothing starts.
- **It's an ordinary `.tar.gz`,** which you can open without stackmove unless it's locked. A `.zip` or `.rar` would lose file owners and permissions.
- FAT32 drives can't hold files over 4 GB. Use exFAT or ext4.

## Move storage

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/storage-dark.png">
  <img src="docs/storage-light.png" alt="A list of folders and volumes by size, with one picked to move to another drive">
</picture>

Pick a Docker volume or folder and a drive with more room. stackmove copies it while your apps run, pauses them for the last changes, and starts them from the new place.

- **Volumes keep their name,** so your compose file doesn't change. Docker is told that the volume's files are now on the other drive.
- **For folders, your compose file is updated,** and the original is kept next to it, ending in `.before-stackmove`.
- **The old copy stays** until you've checked your apps and press **Delete the old copy**.
- **If it's interrupted or an app doesn't start,** everything goes back to the old place.
- The new drive needs a Linux format such as ext4.

You can also pick several and copy them to another server. Only the data goes, not the apps, and the originals stay.

If you later delete a moved volume in Docker, Compose makes a new, empty one in Docker's own folder. Your data is still on the drive.

## Clear out what you don't use

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/declutter-dark.png">
  <img src="docs/declutter-light.png" alt="Unused folders, volumes and images, with sizes, ready to delete">
</picture>

Lists images, volumes and folders that no container uses, running or stopped. You pick what to delete.

- **Nothing is ticked for you.** Folders and volumes are listed apart from images, because they can hold data.
- **Everything is checked again** just before it's deleted. Anything that has come into use is kept.
- **Folders** are listed only when they sit next to your stacks' folders. stackmove can't tell whether something outside Docker uses them.

## What it moves

- Compose files, `.env` files and every folder your containers use, wherever it is
- Named volumes, and the unnamed ones that usually get lost
- File owners, permissions, links and extended attributes
- The exact image version each container runs today, so nothing upgrades mid-move. Images that can't be downloaded again are sent directly
- Shared networks, start order and restart rules. Tunnels and proxies start last
- Stacks deployed with Dockhand, Portainer and similar tools, as long as their settings are in files

## Your compose files

When you move to a new server, the files on your old server are never changed. stackmove works on the copies.

1. **It finds them** where Docker says they are. If Dockhand or Portainer recorded a path inside its own container, stackmove traces it back to the real folder.
2. **It checks them against what's running.** A stack is held back, with the reason, if its file is missing, points to different data than the running app, or relies on settings that aren't saved in a file.
3. **It updates paths only if you rename a folder.** With `/srv/docker` renamed to `/apps`:

   ```yaml
   - /srv/docker/mealie/data:/app/data   # before
   - /apps/mealie/data:/app/data         # after
   ```

   Only the server side of the line changes. `.env` files in the stack's folder are updated too, and each original is kept next to the new one, ending in `.before-stackmove`.
4. **It checks again before starting.** Every volume has to lead to the copied data, or that stack stays off and you're told which line to fix.

Image tags such as `latest` stay as written. The new server gets the version you run today, and updates when you next pull. Paths and addresses inside an app's own settings aren't changed.

## Settings that aren't in a file

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/held-dark.png">
  <img src="docs/held-light.png" alt="A stack that is held back, with a button to save its settings">
</picture>

Tools such as Portainer and Dockhand can keep a stack's settings to themselves. stackmove holds these stacks back, because the app would start without them on the new server.

Press **Save its settings**, and stackmove reads them from the running app and writes them to the stack's `.env` file. It shows you the names first, reads the result back through Docker Compose, and undoes the change if anything would come out differently. Your apps aren't restarted.

## How it protects your data

- **Moving never deletes anything from the old server.** Its containers are stopped, not removed. stackmove only deletes things you pick yourself: an old copy after a storage move, or items you clear out.
- **It won't overwrite files it didn't put there.** If a folder on the new server already has something in it, it stops and tells you.
- **It checks before it stops anything:** free space, ports, devices, container names and missing drives.
- **Data is copied with the apps off,** then both servers are compared. Apps only start if everything matches.
- **Databases get an extra backup** (Postgres, MySQL, MariaDB and MongoDB) in `/var/lib/stackmove/backups`.
- **Each app must point to its copied data.** If a compose file would lead somewhere else, that stack isn't started.
- **It remembers where it was.** Close the browser, lose the connection or restart it, and carry on.

## Going back

Press **Go back to the old server**, or run this on the old server:

```sh
sudo ./stackmove rollback
```

Your apps stop on the new server and start on the old one with their original settings. Anything saved on the new server since the switch isn't copied back. If the new server is dead, turn it off and add `--skip-new-server`.

## What it doesn't do yet

- Containers started with `docker run`, and Docker Swarm services
- Moves between different processor types, such as Intel to ARM
- Volumes that use network storage or special drivers, and macvlan or ipvlan networks
- Files saved inside a container but outside any folder or volume. The scan warns you about databases and common data folders, but it can miss unusual ones
- Changing the new server's IP address. The last page tells you when to do it

stackmove tells you when it finds one of these.

## Good to know

- **Drives you're moving by hand:** choose "It's already there" for that folder in step 3.
- **Both servers need** root access, Docker with the Compose plugin, and rsync. The old server also needs an SSH client, and the new one an SSH server.

## Security

- The page can control both servers as root, so it only opens with the private link printed in your terminal. The link changes each time.
- It uses plain HTTP on your own network. On a server with a public address, it only listens locally and prints an SSH command to reach it. Use `--listen 127.0.0.1:7766` to do that anywhere.
- stackmove makes an SSH key just for the move. **Finish the move** removes it from the new server.
- It never shows or logs passwords from your stacks. The backups, copied files and packed files do contain them. Only root can read the backups, and you can lock a packed file with a password.

## Options

| Command | What it does |
|---|---|
| `sudo ./stackmove` | Opens the step-by-step page |
| `sudo ./stackmove scan` | Lists what would move, in the terminal. Add `--json` for everything |
| `sudo ./stackmove rollback` | Starts your apps on the old server again |
| `./stackmove --demo` | Sample data, touches nothing |
| `--listen 0.0.0.0:7766` | Address and port for the page |
| `--data /var/lib/stackmove` | Where it keeps its key, progress and backups |

## License

[MIT](LICENSE) © 2026 Michael Strasser. The fonts have their own license, listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
