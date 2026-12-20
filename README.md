# T.I.T.A.N

**Timely Intelligence for Tasks, Answers, and Navigation**

[![License: PolyForm Shield 1.0.0](https://img.shields.io/badge/license-PolyForm%20Shield%201.0.0-blue)](LICENSE)

**Timely Intelligence for Tasks, Answers, and Navigation**: a status board and help desk for the people who use Wizard's homelab.

It's like Uptime Kuma, but it shows more on each card. It also has a chat that can fix the common things itself. Examples: the game server is stopped, FAITH stopped answering, the DnD sync hasn't run in a day. Friends and family sign in, see the services meant for them with uptime, and ask for help. Before anything changes, the person presses Yes.

![Your chat with T.I.T.A.N and the shared #room on top, the uptime list below](docs/images/board-chat-room.png)

The page has your own chat and a shared `#room` across the top third, with the list of services below. In the room, people talk to each other (swearing and slurs masked) and can ask T.I.T.A.N with `/titan`. Every service has an **Updates** popup that says who's working on it. See [docs/page.md](docs/page.md).

## How it stays safe

1. **A guard model reads every message first.** It answers *allow*, *ask Wizard* or *refuse*. Plainly destructive asks ("delete / to free space") are refused by a code check before any model sees them. If the guard doesn't answer, nothing runs (it fails closed).
2. **There is no shell.** The helper can only offer named fixes: `check_now`, `start_service`, `restart_service`, `run_sync`, and read `recent_problems`. Each service in `titan.yaml` lists which ones it allows, and for whom.
3. **The person presses Yes.** Their role is checked again when they press it. Each fix has an hourly limit.
4. **titan-hands is a separate container.** It is the only one with the Docker socket, sits on a private network with titan, and has its own allowlist and limit. Even a fooled titan can't make it do anything else.
5. **Wizard hears about it.** Refused asks, things passed on, failed fixes, limits hit and services going down all land in the owner's inbox (and ntfy, if set up).

![A friend asks to delete / and for a password; both are refused](docs/images/refused.png)

## More than up or down

- **Game servers in AMP:** Enshrouded shows "Ready, 2 of 16 players on". Friends can start or restart that one game, not the AMP container.
- **Card info:** Plex streams (Tautulli), requests (Seerr), download queues (*arr), which AI model is loaded (Argos), or any number from a JSON URL.
- **"Is my show coming?":** the chat follows a request through Seerr, Sonarr/Radarr, SABnzbd and Plex (`pipeline:` in `titan.yaml`). It says whether things are moving, idle or stuck, and where.
- **Deep checks (Checkmk style):** Home Assistant (unavailable entities, cameras, updates), house air and motion, Plex (streams, converting, libraries) and the Hermes box (gateway, chat platforms, scheduled jobs). They can say "needs a look" (amber) as well as up and down. [docs/deep-checks.md](docs/deep-checks.md)
- **Uptime from elsewhere:** besides its own checks (http, tcp, container, freshness, AMP), T.I.T.A.N can read an Uptime Kuma status page or Gatus (`kuma: {kind: gatus}`).
- **Plex and Requests pages:** `/plex` shows what's playing, the newest on Plex, libraries and the most watched (like Tautulli); `/requests` lets the family search and ask for a film or show through Seerr as one Family account, waiting for Wizard's yes there. Keys stay on the server. [docs/media.md](docs/media.md)

  ![The Plex page on the Family tablet](docs/images/plex-page.png)
- **Tablets and Home Assistant:** a wall tablet signs in with its own device key (family or owner role) and shows what was asked there. Assist can ask "is Plex down?" through `/api/v1/ask`. [docs/devices.md](docs/devices.md)
- **Root causes:** when the Cloudflare tunnel is down, Plex's card says "Because Outside access is down", and only the tunnel goes to Wizard's inbox.

![A friend starts Enshrouded through AMP; Plex is down because the tunnel is](docs/images/amp-and-root-cause.png)

## Connecting it

Turn on `discover: {docker: true}` and every container on Unraid shows up as a card with an **Open** button. No per-app setup is needed. Labels like `titan.audience=family` decide who sees what. Add an app under `services:` only for fixes or extra info. See [docs/connect.md](docs/connect.md) for the whole picture.

![Containers found through Docker, with Open buttons](docs/images/found-containers.png)

## Who sees what

| Role | Sees | Can fix |
|---|---|---|
| friend | services with `audience: friends` | what those services allow (game servers) |
| family | friends' and family services, plus an **Ask FAITH** link | family services' fixes |
| owner | everything, raw logs (secrets stripped), the inbox, people | everything |

`person: sam` makes a service personal: only Sam (and the owner) see it. Accounts belong to T.I.T.A.N itself (scrypt hashes, lockout after 5 wrong tries, 14-day sessions). Overseer is not a login for anyone. It only reads T.I.T.A.N's event feed.

## Set it up on Unraid

1. `mkdir -p /mnt/user/appdata/titan/{config,data}` and copy `titan.example.yaml` to `config/titan.yaml`. List your services.
2. Copy `.env.example` to `.env`. Set `TITAN_HANDS_TOKEN`, `TITAN_HANDS_CONTAINERS` (the containers titan-hands may touch), `TITAN_FIRST_PASSWORD` and `TITAN_EXPORT_TOKEN`.
3. In Argos, make the model names `titan-guard`, `titan-agent` and `titan-fallback` (see [docs/models.md](docs/models.md)).
4. `docker compose up -d --build`, then open `http://<unraid>:8130` and sign in as `wizard`.
5. Add people on the **Owner** page, or with `docker exec -it titan /titan user add sam family`.

`docker exec titan /titan check` checks `titan.yaml` and tells you what's wrong.

## Try it without touching anything

```sh
./demo/run.sh   # fake Argos, Docker, Kuma, FAITH and a stale DnD sync
```

Open http://127.0.0.1:9910 and sign in as `wizard`, `sam` (family) or `alex` (friend). Each password is `password-<name>`.

## More

- [docs/models.md](docs/models.md): picking the guard, helper and fallback in Argos (local or cloud)
- [docs/actions.md](docs/actions.md): the fixes, AMP game servers, titan-hands' allowlist, and adding a service
- [docs/connect.md](docs/connect.md): how it connects to the homelab, finding containers, labels
- [docs/hermes.md](docs/hermes.md): self-checks and fixes, quiet mode, and telling Hermes
- [docs/skills.md](docs/skills.md): playbooks the helper reads, and adding your own
- [docs/demo-unraid.md](docs/demo-unraid.md): a test on a copy of Wizard's Unraid with real models (`demo/unraid/run.sh`)
- [docs/page.md](docs/page.md): the layout, caveman replies and Explain, the room and `/titan`, updates
- [docs/cards.md](docs/cards.md): extra card info and "down because of something else"
- [docs/devices.md](docs/devices.md): wall tablets and Home Assistant Assist (device keys, `/api/v1/ask`, chats and audit)
- [docs/auto.md](docs/auto.md): the owners' A.U.T.O tab (Wizard's machines, looks, fixes with a Yes)
- [docs/gateway.md](docs/gateway.md): the run gateway shared with A.U.T.O and Overseer (start, follow, stop runs with a key)
- [docs/deep-checks.md](docs/deep-checks.md): Checkmk-style checks for Home Assistant, house air, Plex and the Hermes box ("needs a look")
- [docs/overseer.md](docs/overseer.md): the event feed Overseer reads for training data, and `house_history` (looking back through Overseer)

`go test ./...` runs the tests against fakes.

## License

T.I.T.A.N is source-available under the
[PolyForm Shield License 1.0.0](LICENSE). You can read, run, change and share
it for free, including at work. You can't sell it or offer it as a competing
product or hosted service without permission: open an issue titled
"License request" to ask. [docs/LICENSING.md](docs/LICENSING.md) explains it
in plain English. Versions published before the switch stay under MIT.
