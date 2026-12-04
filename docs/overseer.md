# Overseer feed

Overseer is Wizard's alone. It never signs anyone in to T.I.T.A.N. It reads this feed to collect training data, and T.I.T.A.N may look things up there (below).

```
GET http://titan:8130/api/events?after_id=0&limit=500
Authorization: Bearer <TITAN_EXPORT_TOKEN>
```

The answer is `{"events": [...], "next_after_id": N}`. Pass `next_after_id` back to carry on. The feed is off (503) until `TITAN_EXPORT_TOKEN` is set.

| kind | when | data |
|---|---|---|
| `guard` | every chat message | `who`, `role`, `text`, `verdict`, `reason`, `model` (empty when the code check decided) |
| `conversation` | each allowed message | `who`, `role`, `text`, `reply`, `model`, `calls` (tool calls), `proposals` |
| `action` | a fix declined, done or failed | `who`, `role`, `service`, `action`, `state`, `result`, `via` |
| `state` | a service goes down or comes back | `service`, `name`, `ok`, `detail` |

`who` is a pseudonym (`p_…`), stable per person but never their name. Overseer's redaction still runs over `text` and `reply`.

Guard decisions are labelled examples (allowed against refused, and which model decided). That's good material for training a guard that knows this house. Events are kept for `keep_days` (default 90).

## Looking back: house_history

Overseer embeds what it collects once a night (its `EMBED_AT`, 03:00 by
default), not as it arrives. When the helper needs to know what happened, such
as when Minecraft last crashed or how often Plex restarted this week, it calls
`house_history`. T.I.T.A.N then:

1. asks Overseer to catch up: `POST /api/embed {"wait_seconds": 15}`. Overseer
   embeds what came in since the night, newest first, for up to that long;
2. searches: `GET /api/search?q=...&since=7d&limit=8`.

```yaml
overseer:
  url: http://overseer:8099
  token_env: TITAN_OVERSEER_TOKEN   # the default
  audience: owner                   # or family, friends
  catch_up_seconds: 15              # 1-60; -1 searches without catching up
```

Make the token in Overseer: `docker exec overseer /overseer token add titan lookup`.
A lookup token can only catch up and search the house sources
(Overseer's `OVERSEER_LOOKUP_SOURCES`: T.I.T.A.N's own events, Docker, Unraid,
the forge, fan-bridge, Immich). It can't export, read chats from Argos, Hermes,
FAITH or Omi, or see Home Assistant.

What keeps it safe:

- Owner only by default. `audience: family` opens it to family too.
- Never in the room, whoever asks.
- For anyone but the owner, a hit that names a service they can't see is
  dropped. Secrets are taken out of the rest, as with `recent_problems`.

What goes wrong:

- **`Overseer refused T.I.T.A.N's token`**: it isn't a lookup token, or was
  revoked. Make one as above and restart T.I.T.A.N.
- **"found by keyword only"**: Overseer couldn't embed (no embedding model,
  model calls off, or Argos down). Search still works, by words.
- **"still indexing N newer records"**: there was more new data than
  `catch_up_seconds` allowed. The newest are done; the rest wait for the night.
