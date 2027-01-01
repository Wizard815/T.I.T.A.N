# T.I.T.A.N agent guide

T.I.T.A.N (Timely Intelligence for Tasks, Answers, and Navigation) is a status board and help desk for Wizard's friends and family. Go 1.24, one module, no build step for the page (`internal/web/page.html` is embedded).

| Path | What |
|---|---|
| `cmd/titan` | board, login, chat, Overseer feed |
| `cmd/titan-hands` | the only process with the Docker socket and the AMP login; named operations from its own allowlist, plus the read-only container list (`list`) |
| `cmd/titan-fixer`, `internal/fixer` | a separate program: files `needs_owner` as Forgejo tickets, runs Ithaca in Workshop, opens pull requests ([docs/fixer.md](docs/fixer.md)) |
| `internal/agent` | guard model, helper model with fallback, the code screen |
| `internal/checks` | http, container, Uptime Kuma and freshness checks; uptime |
| `internal/web` | routes, roles, fixes, owner pages |
| `internal/skills` | playbooks (Markdown) the helper reads with read_skill, filtered by role |
| `internal/gateway` | the run gateway ([docs/gateway.md](docs/gateway.md)), identical in A.U.T.O and Overseer; T.I.T.A.N's ops are `internal/web/gateway.go`, the owners' A.U.T.O tab is `internal/web/auto.go` |
| `internal/censor` | the room's word filter (masking, not blocking) |
| `internal/fakes` | stand-ins (AMP) shared by tests and the demo |
| `demo/` | `demo/run.sh` runs everything against `demo/fakeworld`; `demo/unraid/run.sh` is a copy of Wizard's Unraid with real models via `demo/orproxy` (OpenRouter, spend cap) |

## Rules

- **The fixer is not T.I.T.A.N.** It never merges or deploys, its model's only tool is bash in a Workshop room, and T.I.T.A.N never calls it except through the signed hook.
- **No shell, ever.** Fixes are the named actions in `internal/config` and the ops in `internal/hands`. A new fix means a new named action, checked in titan and again in titan-hands.
- **Guard first, allowlist always.** Every chat message goes through `Agent.Check`. The one exception is the quick path (`internal/agent/quick.go`): a plain status question about exactly one service the person can see is answered by code from their own status, with no model, no tools and no fix; fix words, risky words, or a down service they may fix send it through the guard. The guard fails closed (ask_owner). The allowlist, not the guard, is what keeps things safe.
- **No fix for a service that is up** unless the person says something is wrong with it (`Agent.unasked`): a status question never brings an offer, whatever the helper tries.
- **Changing actions need the person's Yes**, checked against their role again when they press it. The one exception is self-heal (`heal`): after triage, T.I.T.A.N may start or restart a listed service that went down, once an hour, never a found container, never while it is quiet. Triage only picks from the fixes it is handed. It waits `heal_wait` (3m) first, skips the model when there is no fix to pick or the service is on `down_ok`, and caps the answer (300 tokens, thinking off).
- **The room is public to everyone signed in.** `/titan` there runs as `RoomUser` (friend at most, no personal services, its own history). Never give it the asker's role or private history.
- **Runs (grants) are owner powers on one service only.** `App.sees`/`App.allows` are the one place they apply; never in the room, never on personal services or found containers. A reset's `changeme` blocks every route but `/api/me`, `/api/logout` and `/api/first`, and runs out after a day.
- **Found containers are look-only.** `discover:` cards never get actions; fixes need a `services:` entry and titan-hands' allowlist. `list` passes on only the labels in `keepLabel`.
- **Events carry pseudonyms, not names.** Overseer is Wizard's alone and only reads `/api/events`.
- **`house_history` looks things up in Overseer** with a lookup token (catch-up, then search of house sources only). Owner by default, never the room; non-owners never get hits about services they can't see.
- **The A.U.T.O tab is owners only** (`/api/owner/auto/*`), never the room. A.U.T.O keeps its own list and Yes; T.I.T.A.N only passes the owner's name with the answer.
- **The chat's machine tools are a signed-in owner's only** (`internal/web/machines.go`): never the room, a device or a gateway key. They read, collect logs or recheck (never a benchmark), and offer at most one fix a turn, which waits for the Yes on the A.U.T.O tab. The chat never answers it.
- **`homelab:` reads are GETs only** (`internal/web/house.go`, [docs/homelab.md](docs/homelab.md)), for the same signed-in owner only. No redirects with a key. A change in one of those apps needs its own named action and a Yes.
- **Auto-fix is the one Yes without a person on machines** (`internal/web/autofix.go`, Wizard's pick 2027-01-01): off by default, only fixes on A.U.T.O's list, never reboot or update_packages, once a day each, three an hour, every one sent to the owner. Don't loosen a limit without Wizard.
- **Gateway callers act as `gateway:<caller>`** with the role from `TITAN_GATEWAY_ROLE_<CALLER>` and the room's limits (no personal services). Only keys with the approve scope get the `fix` op, and the fix still goes through `Decide`. Keep `internal/gateway` identical across the three apps.
- **Devices (tablets, Home Assistant) are their own accounts** from `TITAN_DEVICE_KEY_<NAME>` / `TITAN_DEVICE_ROLE_<NAME>` (`internal/web/devices.go`, [docs/devices.md](docs/devices.md)). Never a person's account or role; never account or password changes, whatever the role; their fixes wait for their own Yes. `/api/v1/*` takes the key as a Bearer token; owners read a device's audit, never a person's chats.
- **The Plex and Requests pages read through T.I.T.A.N** (`internal/web/media.go`, [docs/media.md](docs/media.md)): keys stay in env, posters are proxied (Plex paths and TMDB file names only), who is watching shows only to `media.names`. Asks go to Seerr only as `media.requests.seerr_user` (no auto-approve in Seerr; `auto_approve` approves in T.I.T.A.N as `approve_as`), capped per account per hour; never the room. Only owners and the approvers an owner ticks on the Requests page (settings key `media.approvers`; never a non-owner device) approve or decline, and only the Family account's waiting asks. With `auto_approve`, each ask goes on the owner's check list (settings key `media.review`, `/api/owner/media/review`): Keep or Remove (deletes the request; also the Radarr/Sonarr entry and Seerr record unless it is on Plex or asked for by others), people owners only, never a device.
- **Models are Argos names** (`titan-guard`, `titan-agent`, `titan-fallback`); pick real models in Argos.
- Secrets in env vars only. Dependencies pinned.
- New behaviour gets a test (`go test ./...`); security rules especially. Test names: `TestTitan_*`, `TestHands_*`, `TestConfig_*`, `TestGateway_*`, `TestFixer_*`.
- Run `gofmt -w .` before committing.

Where the work stands and what is next (2026-12-24): [HANDOFF.md](HANDOFF.md).
