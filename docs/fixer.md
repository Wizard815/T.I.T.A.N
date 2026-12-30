# The fixer

`titan-fixer` is a second program, apart from T.I.T.A.N. People can't chat with it. T.I.T.A.N keeps its "no shell, ever" rule.

1. T.I.T.A.N sends `needs_owner` when a named fix can't help.
2. `titan-fixer` files a ticket (a Forgejo issue). One open ticket per service.
3. Ithaca works a fresh clone. Its only tool is bash inside a Workshop room.
4. The fixer checks the diff and runs `go vet` and `go test` in a second, fresh room.
5. It pushes a branch and opens a pull request. You merge. You deploy.

It can only change T.I.T.A.N's code. When the cause is the service or the host, it says so on the ticket.

## What it refuses

A change is thrown away, with a comment on the ticket, when it:

- touches a wall or shared code (`internal/gateway`, `internal/svccheck`, `internal/hands`, the fixer, `go.mod`, Dockerfile, compose, `deploy/`, the agent guides);
- adds a line that looks like a secret, a private address or a home hostname (GitHub is public);
- did not run in a Workshop room, or not all changed files came back.

A failing test still opens a pull request. It says **Tests FAILED** at the top.

## Set up (on the computer that has Ithaca)

```bash
go build -o titan-fixer ./cmd/titan-fixer
```

Put the settings in a file only you can read (`chmod 600`):

| Variable | What |
|---|---|
| `TITAN_FIXER_FORGE_URL`, `TITAN_FIXER_REPO` | Forgejo and `owner/name` |
| `TITAN_FIXER_TOKEN` | a Forgejo token for issues, pull requests and pushing branches. Protect `main` so it can't push or merge there |
| `TITAN_FIXER_WORKSHOP_URL`, `TITAN_FIXER_WORKSHOP_KEY` | its own Workshop caller (`WORKSHOP_KEY_TITAN`, limits with `workspaces=2`) |
| `TITAN_FIXER_ARGOS_URL`, `TITAN_FIXER_ARGOS_KEY`, `TITAN_FIXER_MODEL` | the model Ithaca uses |
| `TITAN_FIXER_IMAGE` | the room's image (default `golang:1.24.9`) |
| `TITAN_FIXER_NETWORK` | `on` lets the room use the network. Default `off` |
| `TITAN_FIXER_ITHACA` | path to `ithaca` |
| `TITAN_FIXER_SECRET` | the same value as T.I.T.A.N's hook secret (only for `serve`) |
| `TITAN_FIXER_AUTO` | `on` works a new ticket without being asked. Default `off` |
| `TITAN_FIXER_PER_DAY`, `TITAN_FIXER_DIR`, `TITAN_FIXER_LISTEN` | 3 runs a day, `fixer-data`, `:8191` |

Run one ticket by hand: `titan-fixer run 12`. Take alerts: `titan-fixer serve`.

For alerts, add to `titan.yaml` and set the secret in T.I.T.A.N's `.env`:

```yaml
notify:
  hooks:
    - {url: http://<fixer-host>:8191/hooks/titan, secret_env: TITAN_FIXER_SECRET}
```

## Tests with the network off

The tests need T.I.T.A.N's Go modules. Build an image that holds them and load it into Workshop's own Docker:

```bash
docker build -f deploy/fixer/room.Dockerfile -t titan-room:1 .
docker save titan-room:1 | docker exec -i workshop docker load
```

Then set `TITAN_FIXER_IMAGE=titan-room:1`, and allow that image in the caller's limits. Rebuild it when `go.mod` changes. `TITAN_FIXER_NETWORK=on` also works, but a room with network can reach your LAN.
