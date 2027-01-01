# The Plex and Requests pages

Two pages for the wall tablets (and anyone signed in with the right role):

- **`/plex`**: like Tautulli's home page. Plex up or down, what's playing
  now (how far in, Direct play or Transcode, quality), the newest on Plex
  (All, Films, TV, Music), library sizes, and the last 30 days: most
  watched films and shows, what it was watched on, and what was watched last.
- **`/requests`**: search for a film or show and ask for it. Every ask goes
  to Seerr as one Seerr account (the Family one), so it waits for the owner
  in Seerr like any other request. The page lists what was asked from
  T.I.T.A.N and how each one is going.

T.I.T.A.N reads Tautulli and Seerr itself, with their keys from env, and
hands the page plain data and posters. No key, Plex token or Seerr password
ever reaches the tablet.

## Set it up

1. In Seerr, make the Family account: **Settings, Users, Create Local
   User** (or import a Plex family user). Give it **Request** only. Leave
   **Auto-Approve** off, so every ask waits for you. Note its number (the
   id in its profile address, `/users/7`).
2. Have Seerr's API key (**Settings, General**) and Tautulli's API key
   (**Settings, Web Interface**) in env. If `pipeline:` already has them,
   the pages use those.
3. Add to `titan.yaml`:

   ```yaml
   media:
     audience: family        # who sees /plex (friends, family, owner)
     names: owner            # who sees who is watching; others see "Someone"; off hides it from everyone
     # tautulli and seerr default to the pipeline's
     # tautulli: {url: http://tautulli:8181, key_env: TAUTULLI_API_KEY}
     # seerr:    {url: http://Seerr:5055, key_env: SEERR_API_KEY}
     requests:
       audience: family      # who may ask
       seerr_user: 7         # the Family account's Seerr id
       per_hour: 5           # asks per T.I.T.A.N account (each tablet) per hour; off = no limit
       # approve_as: 1       # the Seerr user that approves (needs Manage Requests); 1 = Seerr's admin
       # auto_approve: true  # approve every ask right away; no approvers, no buttons
   ```

4. Restart T.I.T.A.N. The board's menu gets **Plex** and **Requests** links
   for those roles.

## Who says yes

Seerr's **Manage Requests** lets someone approve anyone's requests, and it
can't be limited to one requester. So T.I.T.A.N keeps its own list.

An owner opens **Requests** on a computer and finds **Who can approve Family
asks** at the bottom: every Seerr user, with a tick box and the T.I.T.A.N
account they sign in with (filled in when a name matches). Tick, check the
account, **Save**. The page says when someone has no T.I.T.A.N account yet,
and when they can approve anyone's asks in Seerr itself (admin or Manage
Requests there).

Ticked people and owners get **Approve** and **Decline** on the Family
account's asks that are still waiting, and nothing else: T.I.T.A.N checks in
Seerr that the request came from `seerr_user` and is still waiting, then
answers it as `approve_as`. A tablet never approves unless it has the owner
role (the Household tablet), and never changes the list.

With `auto_approve: true`, T.I.T.A.N approves each ask in Seerr as
`approve_as` right after making it, so nothing waits. The approvers list and
the Approve/Decline buttons don't show then. The ask is still made as the
Family account, so Seerr's own history says where it came from. If the
approve step fails, the page says so and the ask waits in Seerr.

Each auto-approved ask also lands in the owner's inbox (and ntfy) as
"<who> asked for it and it's approved". On a computer, an owner's Requests
page shows **Family requests to check**: **Keep** just clears it; **Remove**
deletes the request as `approve_as`. Unless the title is already (partly) on
Plex or someone else asked for it too, it also takes it out of Radarr/Sonarr
(stopping the download and deleting any part already downloaded) and deletes
Seerr's record, so the title reads as not requested again. Tablets never see or answer this list, even with the owner role.
Request is one tap: there is no "are you sure" step any more.

## On a tablet (Home Assistant)

One Webpage card in its own view (panel mode fills the screen). The page has its own Plex and Requests buttons, so one tab is enough; open `/requests` instead to start on Requests:

```yaml
views:
  - title: Plex
    path: plex
    icon: mdi:plex
    type: panel
    cards:
      - type: iframe
        url: http://<unraid-ip>:8130/plex#device=<kiosk-2 key>
        aspect_ratio: 100%
```

`TITAN_FRAME_ANCESTORS` must hold Home Assistant's address, as for the
T.I.T.A.N tab ([devices.md](devices.md)). Use the same address (and key)
the T.I.T.A.N tab already uses: if that one works, these do too.

## What goes wrong

- **"Tautulli isn't answering"**: Tautulli is down, or `media.tautulli`
  (or `pipeline.tautulli`) points at the wrong address. The rest of the page
  still loads.
- **"Seerr said: …"** on an ask: usually the Family account lacks the
  Request permission, or its quota is used up. Fix it in Seerr.
- **"Someone already asked for that one"**: Seerr already has it. It shows
  as Asked for, Coming or On Plex in the search results.
- **"That's 5 asks this hour from here"**: the per-hour cap for that
  T.I.T.A.N account. It resets an hour after the first ask, and after a
  restart. `per_hour: off` takes the cap away; then only Seerr's own limit
  on the Family account (if any) applies, and every ask still waits for a yes.
- **Posters missing**: Plex posters come through Tautulli. Search posters
  come through Seerr's image cache (`/imageproxy`), and from TMDB's image
  server when Seerr has none (T.I.T.A.N needs to reach image.tmdb.org; the
  Seerr key never goes there).
- **Names**: who is watching, top users and player names ("Kim's iPad")
  show only to `media.names`. Everyone else sees "Someone" and the kind of
  player. The Family tablet is in a shared room, so leave it at owner unless
  the family is fine with it.
- **The room** never reaches these pages, and the asks are only ever made
  as the Family Seerr account, never as you.

## "Why isn't it on Plex?"

Ask T.I.T.A.N about a title in chat. With `pipeline:` set, it looks the title up in Radarr or Sonarr (and Seerr), and if the file is wanted and out, runs an interactive search, which grabs nothing. The answer is one of: still waiting for approval, declined, not requested, not out yet, not being watched for, only cam-quality copies, no copies at all, copies that fail the quality rules (with the reasons), or already downloaded. A search is kept for 10 minutes.
