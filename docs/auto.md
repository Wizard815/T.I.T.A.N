# The A.U.T.O section

A.U.T.O is Wizard's own auditor for every machine (agents, Docker, installed
apps, the USB stick). It stays its own app with its own login. T.I.T.A.N has
an **A.U.T.O** tab that only owners see, so Wizard can check the machines
and answer fixes without leaving T.I.T.A.N. The tab talks to the A.U.T.O hub
through its run gateway ([gateway.md](gateway.md)).

![The A.U.T.O tab: machines, a fix waiting for a Yes, and runs](images/auto-section.png)

## Turn it on

1. On A.U.T.O, make a key for T.I.T.A.N:

   ```sh
   AUTO_GATEWAY_KEY_TITAN=$(openssl rand -hex 24)
   AUTO_GATEWAY_SCOPES_TITAN=read,run,approve   # leave out approve to say Yes only on A.U.T.O's page
   ```

2. On T.I.T.A.N, set the same key and the hub's address:

   ```sh
   TITAN_AUTO_URL=http://auto:8140
   TITAN_AUTO_KEY=<the same value>
   ```

3. Restart both. Owners get an **A.U.T.O** button in the menu.

## What the tab does

- **Machines** and **Problems**: A.U.T.O's fleet and its open problems, worst first.
- **Ask A.U.T.O**: any op A.U.T.O offers this key: one machine, its history,
  a look (recheck, logs, benchmark) or a fix.
- **Runs**: what you asked, newest first. A fix waits as **Waiting for a
  Yes**. With the approve scope, an owner presses **Yes** or **No** here and
  A.U.T.O logs "came through titan (signed in as <name>)". **Stop** on a
  waiting fix takes the offer back.

## Rules

- Owners only. Friends, family, people who run a service, and the room never
  reach these routes (`/api/owner/auto/*`).
- A.U.T.O's list is the wall. A fix that isn't on that machine's
  `agent.yaml` is refused by A.U.T.O, whatever T.I.T.A.N sends.
- Events to Overseer say `auto` with a pseudonym, never the owner's name.

## What goes wrong

- **No A.U.T.O button**: `TITAN_AUTO_URL` or `TITAN_AUTO_KEY` is empty, or
  you aren't an owner.
- **"A.U.T.O said: that gateway key isn't known here"**: the two keys don't
  match, or A.U.T.O wasn't restarted after setting it.
- **"A.U.T.O isn't answering"**: the hub is down or the URL is wrong. Both
  containers must share a network (`ai_net`).
- **No Yes button**: A.U.T.O's key for T.I.T.A.N has no `approve` scope.
  Say Yes on A.U.T.O's page instead.
- **Runs vanished**: A.U.T.O restarted. Runs live in its memory; its
  proposals and jobs are still on its own page.

## From the chat

A signed-in owner can also ask in chat ("is everything ok?", "how full are the disks on the nas?", "restart that service"). The helper reads A.U.T.O, collects logs or rechecks a machine, and can offer one fix a turn from that machine's own list. The fix waits for your Yes on the A.U.T.O tab or on A.U.T.O's page; the chat can't say Yes. Family, friends, the room, tablets and gateway keys never get these tools.

## Auto-fix

The **Auto-fix** button on the A.U.T.O tab is off until an owner turns it on. While it is on, T.I.T.A.N looks at A.U.T.O's problems every 3 minutes. A fix that has waited 15 minutes with no answer gets T.I.T.A.N's Yes. For a problem with no fix waiting, the model may pick one restart or clean-up, and A.U.T.O still refuses anything that isn't on the machine's list.

- Never a reboot or a package update.
- Each fix once a day, each problem once a day, three an hour at most.
- A fix you answered is left alone, and **Quiet all** pauses everything.
- Each one lands in your inbox with its result (and on ntfy if set).

It needs the A.U.T.O key to have the approve scope. A problem's text comes from the machine's logs, so treat the machine's A.U.T.O list as what T.I.T.A.N may do there.
