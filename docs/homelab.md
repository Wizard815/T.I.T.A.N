# The rest of the homelab in chat

A signed-in owner can ask about Home Assistant, Argos, Forgejo and Workshop ("any low batteries?", "what's on the MI50s?", "did the last build pass?"). All of it is read only: T.I.T.A.N sends GETs, takes secrets out and changes nothing. Family, friends, the room, tablets and gateway keys never get it.

```yaml
homelab:
  home_assistant: {url: "http://<unraid-ip>:8123", key_env: TITAN_HA_TOKEN}
  argos:          {url: "http://<unraid-ip>:<argos-port>", key_env: TITAN_ARGOS_READ_KEY}
  forgejo:        {url: "http://<unraid-ip>:3030", key_env: TITAN_FORGEJO_TOKEN}
  workshop:       {url: "http://<unraid-ip>:<workshop-port>", key_env: TITAN_WORKSHOP_READ_KEY}
```

Leave a part out to turn it off. Use the smallest key each app has: a read-only Forgejo token, Workshop's read key, an Argos API key. A Home Assistant token can do everything its user can, so make it for a user who is not an admin.

Machines, disks and logs come from A.U.T.O ([auto.md](auto.md)).
