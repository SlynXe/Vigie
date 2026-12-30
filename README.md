# Vigie

**[Version française](README.fr.md)**

A home page for your services, monitors that alert you when something goes down, and charts for your machines: one small program for a home server. A single Go binary of about 13 MB, using about 13 MiB of memory.

<p align="center">
  <a href="docs/home.jpg"><img src="docs/home.jpg" width="49%" alt="Home page: a banner for the monitor that is down, three machines and service cards"></a>
  <a href="docs/usage.jpg"><img src="docs/usage.jpg" width="49%" alt="Usage page: memory, processor and network of each container and service"></a>
</p>

<p align="center"><sub>Screenshots of a test instance, with made-up data.</sub></p>

- **Home**: cards linking to your services, with one address for the local network and one for remote access (a VPN such as Tailscale). Vigie picks the right one from the way you opened the page.
- **Monitors**: HTTP, TCP port, ping and Docker container state, with history and uptime.
- **Systems**: processor, memory, disk, network, temperature and battery of your machine, and of other machines through a small agent; per-container details.
- **Alerts** when a monitor goes down, then when it recovers: Discord, Telegram, e-mail, ntfy or webhook.
- Interface in English (default) or French, SQLite database.

## Quick start

On Linux (PC, server or Raspberry Pi, x86-64 or ARM) with [Docker](https://docs.docker.com/engine/install/) and Docker Compose:

    git clone https://github.com/SlynXe/Vigie.git vigie
    cd vigie
    sh install.sh

The script prints the address to open and the **setup code** to create your account. Without the script: `docker compose up -d --build`, then `docker compose logs vigie` to read the code.

**Coming from Uptime Kuma?** Once Vigie runs, import a copy of its database ([details](#importing-from-uptime-kuma-or-sun-panel)):

    mkdir import
    cp /path/to/kuma.db* import/
    sudo chown -R 1000:1000 import
    docker compose run --rm -v "$PWD/import:/import" vigie import-kuma /import/kuma.db

## Resource usage

| Part | Memory | CPU (share of one core) |
|---|---|---|
| Vigie | about 13 MiB | about 0.6 % |
| Docker reader (optional) | about 9 MiB | about 0.2 % |
| Agent, on another machine | about 6 MiB | about 0.2 % |
| Docker reader of the agent (optional) | about 8 MiB | about 0.1 % |

Memory is what the running containers use (`docker stats`), measured on version 1.4.0 on a 4-core x86-64 home server with 13 monitors, 2 machines and 8 containers; the agent was measured on a small x86-64 VPS. The processor share is averaged over 4 minutes. On disk: the Docker image is about 6 MB to download, the binary about 13 MB, and the data folder should settle around 30 MB for a setup of this size (estimate, not yet observed). Not measured on a Raspberry Pi.

> **Personal project, provided as is, with no warranty and no support.** It has not been audited. Use it at your own risk. Installing it means accepting the [licence](LICENSE) and the [terms of use](CONDITIONS.md). Read the [security notes](#security) before opening it beyond your network.

## Installation

`install.sh` asks for the language, then for the licence and terms to be accepted, then what to install (Vigie or an agent), then the port, whether to add HTTPS and whether Vigie may see your containers. It starts the application and prints its address and the setup code. Open the address in your browser, click “Create account”, enter the code with the username and password of your choice, then accept the licence and the terms. The code stops whoever comes first on your network from taking over the installation.

The first build takes a few minutes on a small machine.

Without the script, the interface is in English; put `VIGIE_LANG=fr` in a `.env` file first to get it in French.

### With a prebuilt image

Each release publishes a Docker image. To use it instead of building, put it in a `.env` file, then run `sh install.sh` again:

    VIGIE_IMAGE=ghcr.io/slynxe/vigie:latest

### Without Docker

Each release provides a `vigie-linux-amd64`, `-arm64` or `-arm` binary. Example systemd service (`/etc/systemd/system/vigie.service`):

    [Unit]
    Description=Vigie
    After=network-online.target

    [Service]
    ExecStart=/usr/local/bin/vigie serve
    Environment=VIGIE_DATA=/var/lib/vigie VIGIE_ADDR=:8095
    StateDirectory=vigie
    DynamicUser=yes
    Restart=on-failure

    [Install]
    WantedBy=multi-user.target

Ping may then need `sysctl net.ipv4.ping_group_range="0 2147483647"`.

### Updating

    git pull
    sh install.sh

The script asks its questions every time: press Enter to keep the previous answer. Your data stays in the `vigie-data` volume.

Forgot your password? `docker exec -it vigie /vigie passwd`

### From the web page

When a new release is published, Vigie shows a banner to the signed-in user and sends one alert. **Settings → Updates** turns the check off (it asks GitHub twice a day), and the alert has its own switch with the other alert rules.

To update with one click, answer yes to “Enable the update button” in `install.sh` (this folder must come from `git clone`). A separate `vigie-updater` service then gets the Docker socket and write access to this folder, and does one thing: fetch the published version, rebuild it (or pull the image, which must be tagged `latest`) and restart Vigie. Agents on other machines are updated separately.

With the button enabled, **Settings → Updates** also offers **Install automatically**, off by default: Vigie then installs each published version without asking, and restarts.

## Settings

Once signed in, everything is set in the interface: cards, their categories and monitors; title, machine name, background and language; what shows on the home page; other systems to monitor; alert channels; shown or hidden containers; your password. The **FR / EN** button at the top changes the language on your own screen.

## Probing without loading the page

An HTTP monitor loads the page, so your statistics (and those of a CDN) count it. To avoid that, use a **TCP port** or **Ping** monitor on the server's own address: the form offers a shortcut for every machine running Vigie or its agent. Such a monitor tells the server answers, not that each site works.

A **Docker container** monitor can watch a container of another machine: choose the machine, then the container. Its agent must be up to date and allowed to read Docker.

## Sites behind Cloudflare

An HTTP monitor can be given a **direct address** (your server's VPN address for instance): Vigie goes straight there, keeping the site name and checking the certificate, so Cloudflare no longer sees it. Your own statistics still count the page: ignore the `Vigie` user agent in your site, or use a TCP monitor. Such a monitor no longer notices an outage of Cloudflare or of DNS.

## Everyday comforts

- **Names instead of identifiers**: rename any container with the ✎ button in Consumption. Servers of a connected Pterodactyl panel are named automatically.
- **Search**: a field in Consumption, and on the home page from six cards on. The `/` key jumps to it.
- **Pause alerts** for 1, 8 or 24 hours during maintenance, in the alert settings. Events are still logged.

## Services outside Docker

Consumption also lists the services of the machine that run outside Docker (a database or a web server installed directly, for instance), with memory, processor and one hour of history. Each line is tagged “service” or “docker” and can be renamed. **Hide…** lets you tick lines to hide on the machine shown (each machine has its own list), and **See what's hidden** brings them back; the settings can also switch off all containers or all services. Plumbing services of the system are left out; **Settings → Containers and services → Also show system services** brings them back.

Vigie only reads the cgroup counters (`/sys/fs/cgroup`, mounted read-only): it cannot start or stop anything. Network use is not measured for services. This needs cgroup v2, the default on current distributions.

## Alerts

Add as many channels as you like in the settings; each one can be tested with a click.

| Channel | What you need |
|---|---|
| Discord | the address of a channel webhook |
| Telegram | a bot token (@BotFather) and the chat identifier, after writing to the bot |
| E-mail | an SMTP server, its port, credentials and addresses |
| ntfy | a topic, on ntfy.sh or your own server |
| Webhook | an address that receives a POSTed JSON |

Beyond monitors, Vigie can warn you (each rule can be switched on or off) about: a power cut on a laptop, a disk almost full, a high temperature, an unreachable machine, an HTTPS certificate about to expire.

**Discord messages.** On a Discord channel, **Customise** changes the outage message and the recovery message separately: title, subtitle, extra text, footer, colour bar, who to mention (@here, @everyone, a role or a member), image, which lines show, plus the displayed name and picture. Texts accept `{name}`, `{state}`, `{reason}`, `{type}`, `{address}`, `{duration}`, `{host}` and `{date}`. A preview follows what you type, and **Send a test** sends it for real.

<img src="docs/discord.png" width="398" alt="Preview in Vigie of a Discord outage message">

<sub>Preview, in Vigie, of the Discord outage message.</sub>

**Who receives what.** By default every alert goes to the channels marked “Default”. In **Settings → Who receives what**, pick other channels for a given monitor, machine or game server. For a channel reserved for one thing, turn its “Default” switch off.

Tokens and passwords are stored encrypted in the database (see Security) and never shown again.

## Game servers (Pterodactyl)

Vigie can list the servers of a [Pterodactyl](https://pterodactyl.io) panel on the home page: state, processor, memory, disk, uptime and address.

1. In the panel, **Account → API Credentials**, create a key (it starts with `ptlc_`). An “Application” key (`ptla_`) will not work.
2. In Vigie, **Settings → Pterodactyl → Add a panel**: give the panel address and the key. You can add up to 10 panels.

Vigie can warn you when a server that was running stays stopped for about a minute, and again when it is back (switch “Game server stopped” in the alert settings).

> A client key has the same rights as your account: console, files, start and stop. Vigie only reads, and never shows the key again, but it is stored in the database (encrypted, see Security). Fill in **Allowed IPs** with the address of the Vigie machine, or use a sub-user account with few permissions.

In Consumption and System, the containers of a connected panel’s servers appear under the server name instead of their identifier.

The panel is read every 30 seconds, up to 100 servers. It needs a valid HTTPS certificate (or plain HTTP on a private network). Without a sign-in, addresses and links to the panel are hidden.

## Monitoring other machines

**Vigie** is installed on one machine only; an **agent** on every other machine to display.

1. In Vigie, **Settings → Systems → Add a system**: a token is shown, only once.
2. On the machine to monitor, copy this folder, run `sh install.sh` and choose “An agent”.
3. Answer the questions: how the metrics arrive, the address, the token, and whether to follow Docker containers.

Two ways for the metrics to arrive, to be chosen the same way in Vigie and in the script:

- **The machine sends them** (usual case): it opens no port and sends its metrics every 10 seconds. Send them over your VPN or over HTTPS: over plain HTTP on the internet, the token would travel unencrypted.
- **Vigie fetches them**: for a machine that must not be able to reach Vigie, a public server for instance. The agent listens on port 8096, **only** on the private or VPN address you give: a port published by Docker bypasses the firewall. Vigie then keeps the token in its database.

> Following containers needs the Docker socket, which gives full control of the machine. It is only mounted in a second container **with no network**, which writes a snapshot the agent reads: the agent reachable from outside has no access to Docker.

## Docker access (optional)

Without it, Vigie works, but without container monitors or per-container usage.

On Raspberry Pi OS, the memory of containers can read 0 until the memory cgroup is enabled: add `cgroup_enable=memory cgroup_memory=1` at the end of the line in `/boot/firmware/cmdline.txt`, then reboot.

> **Warning.** `/var/run/docker.sock` gives **full control of Docker**, so in practice of the whole machine. It is only mounted in a second container, `vigie-docker`, **with no network**, which only reads and writes a snapshot of the containers. Vigie itself never touches the socket.

1. Find the number of the `docker` group: `getent group docker` (third field).
2. Write it in a `.env` file next to `compose.yaml`: `DOCKER_GID=999` (with your number).
3. Restart with the extra file: `docker compose -f compose.yaml -f compose.docker.yaml up -d`.

## Security

- **Viewing without an account only works from your own network**: the visitor must come from a private or VPN address, and open Vigie by an IP address of that kind, a single-word name, or a name ending in `.local`, `.lan`, `.home`, `.internal` or `.ts.net`. Anyone else gets the sign-in screen. If you use your own domain name and want it to show the dashboard without signing in, set `VIGIE_HOSTS=vigie.example.com` (comma separated; `*` removes the protection).
- Behind a reverse proxy, make it send `X-Forwarded-For`, otherwise Vigie only sees the proxy.
- To require an account even at home, turn on “Require sign-in to view” in the settings.
- **HTTPS** (optional): `install.sh` offers it, or add `-f compose.https.yaml`. Vigie then also answers on port 8444 (`VIGIE_HTTPS_PORT`) with a self-signed certificate, whose SHA-256 fingerprint is written in the logs. For a certificate of your own, mount it and set `VIGIE_TLS_CERT` and `VIGIE_TLS_KEY` (restart after renewing it). Agents refuse a self-signed certificate: leave them on HTTP over your VPN.
- **Do not expose the HTTP port to the internet**: publish the HTTPS one, or put a reverse proxy providing HTTPS in front.
- A port published by Docker usually bypasses `ufw` rules. By default Vigie listens on every IPv4 address; set `VIGIE_ADDRESS` in `.env` to limit it to one (your VPN address for instance). `VIGIE_ADDRESS=[::]` adds IPv6, which is often reachable from the internet.
- To report a vulnerability, or to change the encryption key, see [SECURITY.md](SECURITY.md). Editing `VIGIE_KEY` alone is not enough: the stored secrets would become unreadable.
- Sign-in attempts are limited per address, and more strictly for addresses from the internet.
- Alert tokens, webhooks, panel keys and agent tokens are encrypted in the database (AES-256-GCM). The key is `VIGIE_KEY`, written by `install.sh` in `.env`; without it, Vigie creates `secret.key` next to the database. Encryption protects a copy of the database alone, not someone who can read both, or who controls the machine.

## Importing from Uptime Kuma or Sun-Panel

The Uptime Kuma commands are in the [quick start](#quick-start). Work on a **copy** of the database (the original is never modified), preferably taken with the tool stopped. For Sun-Panel, same idea with `database.db` and the `import-sunpanel` command.

From Uptime Kuma, Vigie takes the HTTP, port, ping and Docker monitors with their groups, and the Discord, Telegram and webhook alerts. “Keyword” and “JSON query” monitors become plain HTTP monitors, which no longer check the content; other types are skipped, and listed. If you had no alert channel yet, alerts stay off after the import to avoid duplicates: turn them back on in the settings. Then delete the `import` folder, which contains sensitive data.

## Command line

The command names are **in French only**, even when the interface is in English: `sonde` is a monitor, `alertes` alerts, `systeme` a machine; `liste` lists, `ajouter` adds, `supprimer` deletes.

    docker exec vigie /vigie sonde liste
    docker exec vigie /vigie alertes off
    docker exec vigie /vigie alertes test
    docker exec vigie /vigie help

`alertes off` stops all alerts and `alertes on` resumes them. `docker exec -it vigie /vigie passwd` sets a forgotten password.

Environment variables: `VIGIE_KEY`, `VIGIE_HTTPS_ADDR`, `VIGIE_TLS_CERT`, `VIGIE_TLS_KEY`, `TZ`, `VIGIE_LANG` (`fr` or `en`), `VIGIE_HOSTNAME`, `VIGIE_ADDR`, `VIGIE_DATA`.

Data is in the `vigie-data` Docker volume. Back it up, along with the `.env` file: without its `VIGIE_KEY`, alert channels, panels and agent tokens have to be entered again.

## History

Detailed over 7 days, then hourly averages over 90 days. Outages are kept for a year.

## Development

    docker run --rm -v "$PWD":/src -w /src -e CGO_ENABLED=0 golang:1.26-alpine go test ./...

## Licence

[MIT](LICENSE) © 2026 SlynXe.
