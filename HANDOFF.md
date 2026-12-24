# Handoff: T.I.T.A.N

For any model or person picking this repo up without the earlier chats. Written 2026-12-24. Code and docs in this repo win over this page when they differ.

The status board and help desk for friends and family.

## Read first
- `AGENTS.md`: layout and rules.
- `docs/devices.md`, `docs/media.md`, `docs/gateway.md`.
- Handoff share: `memory/titan-auto-wiki.md`.

## Where things stand
- The live copy is a local branch: main at PR 8 plus the board fix from branch `claude/park-down-ok`. `main` has moved on since (sign-in through Authentik).
- Plex and Requests pages are live for the family tablet.

## Next steps
- Merge or re-apply `claude/park-down-ok` before the next deploy, or the board fix is lost.
- Asked for, not built: more tools for owner and family with a safety check, a backup of whatever is touched, and those backups deleted 10 days after the user says it's fixed.

## Build and check
- `gofmt -w . && go test ./...`. Demo: `demo/run.sh`.

## Don't
- Don't change `internal/gateway` or `svccheck` here alone. The same code lives in other repos.
- Don't put addresses, hostnames, logins, people's names or keys in this repo. Secrets live in environment files on the servers; docs name the variable only.
- Don't deploy, restart or change live settings without Wizard's OK. Tag the running image first so there is a way back.

## The rest of the notes
The full handoff (all systems, live paths, per-topic notes, project memory) is on the homelab NAS share: `HomeLab/handoff/START-HERE.md`. It isn't in this repo because it holds private details.
