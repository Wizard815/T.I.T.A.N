# Deep checks

A deep check asks an app's own API how it is doing, the way Checkmk does,
instead of only "does it answer". It answers one of:

| Checkmk | On the card | What happens |
|---|---|---|
| OK | Up | nothing |
| WARN | Up, amber, "Needs a look" | one update on the card, one note in Wizard's inbox (and ntfy), a `needs_look` hook to Hermes. No triage, no self-heal: nothing is down |
| CRIT | Down | the same as any down card: inbox, triage, self-heal if allowed |
| UNKNOWN | Down | the check isn't set up right (no token in the env var) |

The detail lines (cameras down, failing jobs, libraries) show under the card.
A WARN still counts as up for uptime. The last 40 beats show WARN in amber.

The checks live in `internal/svccheck`. It uses only the standard library and
knows nothing about T.I.T.A.N, so Overseer keeps the same files (and A.U.T.O
can, if it joins T.I.T.A.N). Change it in one repo and copy it to the others.
The ideas come from NetworkChuck's Checkmk guide (`check_homeassistant.py`,
`check_plex.py`, the Hermes local check). Checkmk itself isn't used.

## Home Assistant

```yaml
check:
  homeassistant:
    url: http://homeassistant:8123
    token_env: HA_TOKEN            # long-lived token, HA profile > Security
    cameras: {warn: 1, crit: 3}    # default warn: 1
    unavailable: {warn: 10}        # entities unavailable; default off
    count_unknown: false           # buttons and scenes sit at "unknown" on purpose
    ignore: [sensor.shed_temp, switch]   # ids or whole domains
```

Reads `/api/config` and `/api/states`. Shows the version, how many entities
are unavailable and of what kind, which cameras are down, and updates waiting.
CRIT when HA isn't running or the token is turned down. Camera names are
shown, so give the card an audience that may see them.

## House (lights, air, motion)

```yaml
check:
  house:
    url: http://homeassistant:8123
    token_env: HA_TOKEN
    co2: {warn: 1000, crit: 2000}   # ppm, the defaults
    pm25: {warn: 35, crit: 55}      # µg/m³, the defaults
    motion: 1h                      # window for motion events
```

Lights on (light groups aren't counted twice), the worst air reading of each
kind (CO2, PM2.5, PM10, VOC) and motion events per room. Only air warns.

## Plex

```yaml
check:
  plex:
    url: http://binhex-plexpass:32400
    token_env: PLEX_TOKEN           # X-Plex-Token
    streams: {warn: 6}              # default off
    transcodes: {warn: 3, crit: 5}  # streams being converted; default off
    skip_libraries: false           # one call per library to count items
```

Version, streams playing, how many convert, items per library. Who is watching
what is never read into the card: the board is shared. CRIT when Plex doesn't
answer or turns the token down. A library that can't be counted is named.

## Hermes box

```yaml
check:
  hermes:
    url: http://<hermes-box>:8642   # Hermes's API server platform
    key_env: HERMES_API_KEY         # optional; API_SERVER_KEY on the Hermes box
    stale: 10m                      # Hermes's status file older than this: WARN
    skip_jobs: false
```

Without a key it only checks `/health`. With the key it reads
`/health/detailed` and `/api/jobs`:

- gateway not running: CRIT;
- a chat platform (Mattermost, Telegram...) not connected: WARN;
- a readiness probe not ok (disk nearly full, config, state db): WARN;
- the status file not written for `stale`: WARN ("may be stuck");
- a scheduled job failing: WARN, with its name.

**What goes wrong:** Hermes has no read-only key. `HERMES_API_KEY` is its full
key, which can also start runs and change jobs. T.I.T.A.N only sends GETs, but
anyone who reads titan's env could do more. If that's too much, leave
`key_env` out.

## Numbers

Each answer also carries numbers (entities, cameras_unavailable, streams,
transcoding, library_movies, jobs_failing...). T.I.T.A.N doesn't graph them;
Overseer runs the same checks and keeps the numbers (its `checks` collector).
