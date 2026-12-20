# Tablets and Home Assistant

A wall tablet or Home Assistant can use T.I.T.A.N with a **device key**
instead of a password. Each key is its own account: it sees what its role
sees and asks through the same guard, helper and allowlist as the page.

## Set it up

One pair of env vars per device. The name after `TITAN_DEVICE_KEY_` becomes
the account (`KIOSK_2` is `kiosk-2`):

```sh
# Family tablet (Kiosk 2): family role
TITAN_DEVICE_KEY_KIOSK_2=<openssl rand -hex 24>
TITAN_DEVICE_ROLE_KIOSK_2=family

# Household tablet (Kiosk 1): owner role, so the A.U.T.O tab shows too
TITAN_DEVICE_KEY_KIOSK_1=<openssl rand -hex 24>
TITAN_DEVICE_ROLE_KIOSK_1=owner

# Let Home Assistant show the page in a frame (its own address)
TITAN_FRAME_ANCESTORS=https://ha.example.com http://<ha-ip>:8123
```

Restart T.I.T.A.N. It makes the accounts at startup and removes a device's
account (and its sign-ins) when its key is taken out. What goes wrong:

- A key under 24 characters, or a role that isn't friend, family or owner:
  T.I.T.A.N won't start, and says which variable.
- A person already has that name: T.I.T.A.N won't start. Pick another
  device name.
- The role default is family. Owner gives the tablet every owner power
  except accounts and passwords: anyone standing at it can restart things
  and read the inbox. Only give it to a tablet in a room you trust.

A device never changes accounts or passwords, whatever its role. Its role
and key live in env; the People page won't change or remove it. A family
device never sees anyone's personal services. Its fixes still need its own
Yes, pressed on that device, and the hourly limits apply.

## The page on a tablet

Open the page with the key after `#device=`:

```
http://<unraid-ip>:8130/#device=<key>
```

The page swaps the key for a normal sign-in and drops it from the address.
The part after `#` is never sent to the server, so the key stays out of
logs. In Home Assistant this is a Webpage card. The key then sits in the
dashboard's config, so keep that dashboard's editing to admins.

The page has two layouts. Tablets (device keys) and touchscreens get the
**touch layout**: FAITH's dark kiosk colours, big buttons, a status strip
("All good" or "2 down"), quick-question buttons, fixes as big Yes/No
buttons, and both chats always on screen. Landscape puts the chats on the
left and the board as tiles on the right; portrait puts the chats on top.
Computers keep the computer layout. The **Touch layout / Computer layout**
button switches, and the tablet remembers it. `?ui=touch` or `?ui=desktop`
in the link forces one (`https://titan.example.com/?ui=touch#device=<key>`).

On a tablet the page shows:

- both chats at once, even upright: the chat with T.I.T.A.N, with what
  was asked there before ("everyone at this tablet sees this"), and the
  `#room` everyone signed in shares;
- **Asked on this tablet**: each ask with its verdict (answered, passed on,
  refused) and each fix it was offered, with what happened;
- no Account tab.

Owners see **Tablets: what they asked** on their board, with a pick list
of the devices. Owners never read a person's chats there.

If the frame stays blank, `TITAN_FRAME_ANCESTORS` is missing Home
Assistant's exact address (scheme, host and port). If the tablet shows the
sign-in form, the key in the link is wrong; the form says so.

If T.I.T.A.N's outside address goes through Authentik, the tablet and Home
Assistant can't get past its login. Use the LAN address, or let `/` and
`/api/` through for the tablets' addresses only.

## The API

Every call takes `Authorization: Bearer <device key>`.

| Call | Does |
|---|---|
| `POST /api/v1/ask` `{"message": "is plex down?", "conversation_id": "...", "plain": true}` | Asks T.I.T.A.N. No `conversation_id` starts a new one. `plain` answers in full sentences (for a voice). Returns `{reply, conversation_id, verdict, proposals}` |
| `GET /api/v1/conversations` | This device's conversations, newest first |
| `GET /api/v1/conversations/{id}` | One conversation's turns (`page` is the page's own chat) |
| `GET /api/v1/audit` | What it asked, the verdicts, and its fixes with their state |
| `GET /api/v1/board` | The board as this device sees it |
| `POST /api/v1/proposals/{id}` `{"yes": true}` | The Yes (or No) for a fix this device was offered |

Plain status questions about one service ("is plex down?", "how's
minecraft", "plex status") are answered straight from the board, with no
model: well under a second. Anything else goes through the guard and the
helper and takes as long as the models do (tens of seconds on a busy
Argos). A down service this device may fix also goes to the helper, so it
can offer the fix. `plain: true` takes Markdown out of the reply.

T.I.T.A.N chats are short-lived: saved turns and the helper's memory of a
chat go after 3 days (`TITAN_CHAT_KEEP`, e.g. `72h`). So the tablet's
**Asked on this tablet** list covers the last 3 days of asks; the fixes it
was offered stay listed. The room keeps its own log, and Overseer keeps the
long record under pseudonyms. A wrong key
is refused (401); 20 wrong keys from one address in 10 minutes are slowed
down (429).

## Home Assistant Assist

Ask "is plex down?" in Assist and T.I.T.A.N answers. Put the key in
`secrets.yaml` as `titan_family_auth: "Bearer <kiosk-2 key>"`, then:

```yaml
# configuration.yaml
rest_command:
  titan_ask:
    url: http://<unraid-ip>:8130/api/v1/ask
    method: POST
    headers:
      Authorization: !secret titan_family_auth
    content_type: application/json
    payload: '{"message": {{ message | tojson }}, "plain": true}'
    timeout: 90

intent_script:
  TitanAsk:
    action:
      - action: rest_command.titan_ask
        data:
          message: "{{ question }}"
        response_variable: titan
      - stop: ""
        response_variable: titan
    speech:
      text: "{{ action_response.content.reply if action_response.status == 200 else 'T.I.T.A.N is not answering. Check that its container is running.' }}"
  TitanStatus:
    action:
      - action: rest_command.titan_ask
        data:
          message: "Is {{ service }} down?"
        response_variable: titan
      - stop: ""
        response_variable: titan
    speech:
      text: "{{ action_response.content.reply if action_response.status == 200 else 'T.I.T.A.N is not answering. Check that its container is running.' }}"
```

```yaml
# custom_sentences/en/titan.yaml
language: en
intents:
  TitanAsk:
    data:
      - sentences:
          - "ask titan {question}"
  TitanStatus:
    data:
      - sentences:
          - "(is|are) {service} (down|up|working|broken)"
lists:
  question:
    wildcard: true
  service:
    wildcard: true
```

"Is Plex down" goes to T.I.T.A.N as "Is Plex down?". Other questions start
with "ask titan". A wildcard like this catches every "is ... down"
sentence, so an HA question such as "is the garage door down" goes to
T.I.T.A.N too; narrow the list to your service names if that bites. This
example hasn't been run on a real Home Assistant yet. A fix T.I.T.A.N offers by voice still needs a
Yes on the tablet's page: Assist can't press it. The answer can take as long
as the models do, hence the 90 second timeout.

Use the Family key here unless Assist is only used in the Household's
rooms: whatever Assist asks, it asks with that key's role.
