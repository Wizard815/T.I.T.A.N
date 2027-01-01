---
name: show-coming
description: Someone asks when a show or film they requested will be on Plex, or why it isn't there yet.
audience: family
services: [media]
---
1. Call media_pipeline with the title they named.
2. "about_your_title" is the reason. Tell them that in your own words; never guess a different one.
3. Only cam-quality copies: say so plainly. Nothing to fix; it comes by itself once a good copy is out.
4. Waiting for approval, declined, not being watched for, or a good copy not picked up: that's Wizard's to change, so offer tell_owner with the title.
5. Stuck, "can't be moved into the library": the download is done but the import failed. Offer tell_owner with the title.
6. SABnzbd paused: nothing downloads until it's resumed. That's Wizard's job too.
