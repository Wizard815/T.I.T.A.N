# How T.I.T.A.N connects to the homelab

Most apps need no setup. T.I.T.A.N finds them through Docker. Only add a line in `titan.yaml` when you want fixes, extra card info, or a check that's better than "is the container running".

```
                      browser (friends, family, you) ──► titan :8130
                                                          │
         ┌───────────────────────┬────────────────────────┼─────────────────────────┐
         ▼                       ▼                        ▼                         ▼
  titan-hands :8111        Argos :8080/v1          Uptime Kuma / Gatus     app APIs (read only)
  (titan_inside net)       (ai_net)                (optional)              Tautulli, Seerr, *arr,
  the Docker socket,       guard, helper and                               SABnzbd, Argos /running
  the AMP login            fallback models
         │
   Docker on Unraid ── every container: name, state, health, ports, Unraid web UI link
   AMP ── game servers (Enshrouded)

  Overseer ──reads──► titan /api/events (pseudonyms, Bearer token).
  titan ──house_history──► Overseer /api/embed then /api/search (lookup token; optional, see docs/overseer.md)
```

## 1. Containers: automatic

Turn this on once:

```yaml
discover:
  docker: true
  host: 192.168.20.5     # your Unraid IP, fills [IP] in Unraid's web UI links
  audience: owner        # found containers are yours alone unless a label says otherwise
  skip: [some-helper]    # names to leave out
```

Every running container becomes a card under **Containers**, with an **Open** button taken from Unraid's web UI setting. A container that was running and then stops stays on the board as down. Containers that were already stopped when T.I.T.A.N started (like Immich today) stay hidden. Set `stopped: true` to show them too.

To show a container to friends or family, or to tidy it up, add labels. On Unraid that's the container's **Extra Parameters**, for example `--label titan.audience=family --label titan.group=Media --label titan.name=Plex`.

| Label | Does |
|---|---|
| `titan.enable=false` | leaves it out |
| `titan.name`, `titan.group`, `titan.about` | the card's name, group and line |
| `titan.audience=friends` / `family` | who sees it (default `discover.audience`) |
| `titan.url` | the Open button, instead of Unraid's web UI link |

Found cards are look-only. To let people **start or restart** something, list it under `services:` with `actions:` **and** put it in `TITAN_HANDS_CONTAINERS`. A listed service replaces its found card, matched by container name.

titan-hands only passes on names, images, state, health, published ports and these few labels. It never sends env vars or mounts. Set `TITAN_HANDS_DISCOVER=0` on titan-hands to turn listing off.

## 2. Uptime: built in, or your uptime app

- T.I.T.A.N checks on its own: containers, `http`, `tcp`, `freshness` (a "last ran" time), AMP and the media pipeline.
- If you already run Uptime Kuma or Gatus, point `kuma:` at it. With `import_all: true`, its monitors show up too. Use this for things outside Docker, like the router or the NUC.

## 3. Card info and "is my show coming?"

These are read-only API calls with keys from env vars, set up per app: `info:` on a card, and `pipeline:`. See [cards.md](cards.md).

## 4. Links to apps

`link: http://...` on any service in `titan.yaml` adds the same Open button.

## 5. Another PC

A second PC gets its own titan-hands that dials home. It holds that PC's Docker socket and its own allowlist, opens no port, and titan sends it work over its poll.

1. On titan: add `hands.remotes: [{name: pc2, token_env: TITAN_HANDS_PC2_TOKEN}]` and put a long random token in that env var.
2. On the other PC: `deploy/remote-hands/compose.yaml` with `TITAN_HOME` (titan's address), the same token as `TITAN_HANDS_TOKEN`, and `TITAN_HANDS_CONTAINERS` (what it may touch there).
3. Give that PC's services `host: pc2`. Checks, logs and fixes for them go to pc2's hands. Its allowlist and hourly limit apply there, whatever titan asks.

What goes wrong:

- **"the titan-hands on pc2 isn't connected"**: it hasn't polled in 45 seconds. Check its container and that it can reach `TITAN_HOME`. Its log says "can't reach titan" with the reason.
- **"Wrong token for a remote titan-hands"** in its log: the two tokens differ.
- `GET /api/owner/hands` shows each remote, online or not, and its last poll.
- Found containers (`discover:`) are read from the main hands only, not from remotes yet.

## 6. DASH, the handheld

DASH's T.I.T.A.N mod reads `GET /api/glance` with `Authorization: Bearer <TITAN_GLANCE_TOKEN>`. It gets counts (up, down, pending, owner notes), up to 6 down services with the reason and the "down because" service, and up to 40 services with their status:

```json
{"up": 11, "down": 1, "pending": 0, "notes": 2, "every": 60,
 "down_list": [{"name": "Plex", "detail": "no answer", "cause": "Outside access"}],
 "services": [{"name": "Plex", "status": "down"}]}
```

It sees what a family member sees in the room: no one's personal services, no actions, no chat. It's off (503) until `TITAN_GLANCE_TOKEN` is set. Use a different token from `TITAN_EXPORT_TOKEN`.

## 7. Sign in with Authentik

Behind the reverse proxy's Authentik gate, a person's Authentik login opens
T.I.T.A.N with no second password. The proxy sends `X-authentik-*` headers and a
shared secret, `X-Authentik-Gate`; T.I.T.A.N ignores the headers unless the secret
matches.

```
TITAN_AUTHENTIK_GATE_SECRET=<the secret the proxy sends>
TITAN_AUTHENTIK_USERS=blake=wizard,madi=madi   # Authentik name -> T.I.T.A.N account; unlisted = same name
TITAN_AUTHENTIK_CREATE=on                       # optional: make the account on the first Authentik sign-in
```

- Without `TITAN_AUTHENTIK_CREATE=on`, only people who already have a T.I.T.A.N
  account get in, and the owner makes accounts.
- With it on, a person in a house group who has no account gets one on their
  first visit, at their group's role (`friends`/`guests` friend, `household`/
  `family` family). `admin` makes a family account, never an owner: only an owner
  makes an owner. The new account's password is random and unknown; they sign in
  through Authentik, or an owner's reset gives them one. Who may come in is
  decided in Authentik (the T.I.T.A.N app's group bindings), so only an Authentik
  admin can let someone in.
- Authentik's groups never raise the role of an account that exists; the owner
  changes roles in T.I.T.A.N.
- The person's Authentik group must reach their T.I.T.A.N role, or nothing opens:
  `admin` opens owner; `household`, `family` (and FAITH's old `parent`,
  `kid-pro`, `kid-lite`) open family; `friends` and `guests` open friend. Take
  someone out of a group and their Authentik sign-in stops; a session they
  already have runs out as usual (14 days), and the password still works.
- The page (`GET /`) starts a normal session; passwords keep working.
- Unset the secret to turn it off.

## What's not connected (yet)

- **Argos's system monitor** sees only Argos's own box (CPU, GPUs). T.I.T.A.N can show GPU numbers from `GET /api/gpu/latest` with a `json` info line, but that's not a source of containers.
- **Overseer** already collects Docker, Unraid, Home Assistant, Hermes, Argos and Omi. A read-only `GET /api/inventory` there could later feed T.I.T.A.N everything at once, including non-Docker things. That's an Overseer change, not built.

### Authentik password resets

A signed-in person can ask for a reset of their own Authentik password on
their Account page. The ask waits on the owner's page (Authentik resets). When
an owner presses Yes, T.I.T.A.N asks Authentik to email a one-time recovery
link to that person's Authentik email. T.I.T.A.N never sees the link. Decline
sends nothing.

```
TITAN_AUTHENTIK_API_URL=https://auth.example.com
TITAN_AUTHENTIK_API_TOKEN=<token of an Authentik service account>
TITAN_AUTHENTIK_EMAIL_STAGE=<id of the email stage that sends the link>
```

- Make a service account in Authentik. Give it "Can view User" globally. Give
  it "Reset Password" and "Add user" only on the accounts of people who may
  use the button (Authentik 2026.11 checks both for a recovery email). Never
  on an admin account or another service account. A global "Add user" would let
  a leaked token create users straight into a group, and a global "Reset
  Password" would let it reset an admin.
- The service account also needs "view" on that one email stage, or Authentik
  answers "Email stage not found". Authentik needs working email too.
- Only for the person's own account (their T.I.T.A.N name, mapped back through
  `TITAN_AUTHENTIK_USERS`). Never a tablet or device account, never the room.
  Only owners who are people answer.
- Asks live only in T.I.T.A.N's memory. A restart drops waiting asks.
- Unset the URL, token or stage to turn it off.
