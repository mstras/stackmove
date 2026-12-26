<picture>
  <source media="(prefers-color-scheme: dark)" srcset="logo/stackmove-logo-dark.png">
  <img src="logo/stackmove-logo-light.png" alt="stackmove" width="420">
</picture>

Move your Docker Compose stacks, with all of their data, to a new server.

stackmove finds every stack and everything it stores, copies it while your apps keep running, then switches over when you say so. If something goes wrong, one button starts everything on the old server again.

It's one file with a step-by-step page. There is nothing to set up on the new server except Docker, rsync and one pasted line.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/moving-dark.png">
  <img src="docs/moving-light.png" alt="Half the stacks have moved to the new server and the rest are on their way">
</picture>

> **Early version.** Test it with one or two small stacks first, and have a backup of anything you can't replace.

## Get started

The first release isn't out yet, so for now build it yourself: install Go and run `go build .` in this folder. Once it's out, run this on the **old** server:

```sh
curl -fL -o stackmove https://github.com/mstras/stackmove/releases/latest/download/stackmove-linux-amd64
chmod +x stackmove
sudo ./stackmove
```

Use `stackmove-linux-arm64` on a Raspberry Pi or other ARM server. Open the link it prints from any device on your network, and follow the page.

To see it first without touching anything, run `./stackmove --demo`.

## The five steps

| | |
|---|---|
| **1. Look.** Finds your stacks and data, and tells you about anything unusual. Only reads. | ![The first page, showing 14 stacks that can move](docs/look.png) |
| **2. Connect.** Paste one line on the new server, then type its address. | ![Connecting the new server](docs/connect.png) |
| **3. Choose.** Pick what moves. Rename folders on the way, and your compose files are updated to match. | ![Choosing stacks and folders](docs/choose.png) |
| **4. Copy.** The long part. Your apps stay up, and you can stop and continue. | ![Copying while apps run](docs/copy.png) |
| **5. Switch.** Apps stop, the last changes copy, and apps start on the new server. | ![Ready to switch over](docs/switch.png) |

It works on a phone too:

![Three stackmove pages on a phone](docs/phone.png)

## What it moves

- Compose files, `.env` files and every folder your containers use, wherever it is
- Named volumes, and the unnamed ones that usually get lost
- File owners, permissions, links and extended attributes
- The exact image version each container runs today, so nothing upgrades mid-move. Images that can't be downloaded again are sent directly
- Shared networks, start order and restart rules. Tunnels and proxies start last
- Stacks deployed with Dockhand, Portainer and similar tools, as long as their settings are in files

## How it protects your data

- **Nothing is ever deleted from the old server.** Its containers are stopped, not removed.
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
- Files saved inside a container but outside any folder or volume
- Changing the new server's IP address. The last page tells you when to do it

stackmove tells you when it finds one of these, except for files saved only inside a container.

## Good to know

- **Drives you're moving by hand:** choose "It's already there" for that folder in step 3.
- **Folder names:** the original of each edited file is kept next to it, ending in `.before-stackmove`.
- **Both servers need** root access, Docker with the Compose plugin, and rsync. The old server also needs an SSH client.

## Security

- The page can control both servers as root, so it only opens with the private link printed in your terminal. The link changes each time.
- It uses plain HTTP on your own network. On a server with a public address, it only listens locally and prints an SSH command to reach it. Use `--listen 127.0.0.1:7766` to do that anywhere.
- stackmove makes an SSH key just for the move. **Finish the move** removes it from the new server.
- It never shows or logs passwords from your stacks. The backups and copied files do contain them, and only root can read the backups.

## Options

| Command | What it does |
|---|---|
| `sudo ./stackmove` | Opens the step-by-step page |
| `sudo ./stackmove scan` | Lists what would move, in the terminal. Add `--json` for everything |
| `sudo ./stackmove rollback` | Starts your apps on the old server again |
| `./stackmove --demo` | Sample data, touches nothing |
| `--listen 0.0.0.0:7766` | Address and port for the page |
| `--data /var/lib/stackmove` | Where it keeps its key, progress and backups |

## Credits

The fonts are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
