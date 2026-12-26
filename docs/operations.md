# Operating mise

Running mise behind a reverse proxy, backing it up and restoring it,
sending email, offline use and single sign-on. The variables are listed in the [README](../README.md#configuration);
every one has a matching flag.

## Reverse proxy

mise speaks plain HTTP. Put a reverse proxy in front for TLS. Two things
matter beyond a plain `proxy_pass`:

- **Live updates use Server-Sent Events** on `GET /live`. The response is a
  stream that stays open as long as the tab does, with a heartbeat every 25
  seconds. The proxy must pass it through unbuffered and must not end it on a
  read timeout. mise sends `X-Accel-Buffering: no` on the stream, which nginx
  honours, but turning buffering off for `/live` explicitly costs nothing.
- **Serve HTTP/2 to browsers.** Over HTTP/1.1 a browser opens at most 6
  connections per origin, and every open tab holds one for its stream. With a
  few tabs open the rest of the app stalls. HTTP/2 multiplexes all of them
  over one connection. The proxy can talk HTTP/1.1 to mise.

### Caddy

Caddy serves HTTP/2 (and HTTP/3) by default, flushes `text/event-stream`
responses immediately and sets `X-Forwarded-For` and `X-Forwarded-Proto`.

```caddyfile
mise.example.com {
	reverse_proxy 127.0.0.1:8080
}
```

### nginx

```nginx
server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name mise.example.com;

    ssl_certificate     /etc/letsencrypt/live/mise.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mise.example.com/privkey.pem;

    # Recipe photo uploads are up to 15 MB.
    client_max_body_size 16m;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }

    location = /live {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 1h;
    }
}
```

`http2 on;` needs nginx 1.25.1 or newer; older versions take
`listen 443 ssl http2;` instead.

### Kubernetes ingress

The Helm chart ships no Ingress; point yours at the chart's Service on its
own host (see `MISE_BASE_URL`). Traefik passes event streams through
unbuffered by default. ingress-nginx buffers and cuts idle connections
after 60 seconds, so give the Ingress for mise:

```yaml
metadata:
  annotations:
    nginx.ingress.kubernetes.io/proxy-buffering: "off"
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
    nginx.ingress.kubernetes.io/proxy-body-size: "16m"
```

Set `MISE_TRUSTED_PROXIES` to the ingress controller's pod network, e.g. the
cluster's pod CIDR.

### `MISE_BASE_URL`

The public URL, e.g. `https://mise.example.com`. mise uses it for links in
invite and password-reset emails, to decide whether cookies get the `Secure`
attribute, and as a trusted origin for form posts when the proxy rewrites the
`Host` header. If it is unset at first run, the setup page proposes the
origin the request came in on and stores it; setting the variable overrides
the stored value. Set it explicitly behind a proxy.

mise must be served at the root of its own host: `https://mise.example.com`
or `https://mise.home.example.com` works, `https://example.com/mise` does not.
Routes, assets, cookies and the service worker all live at `/`, so mise
refuses a base URL with a path at startup and in the setup form. Give it a
subdomain instead of a path on a shared one.

### `MISE_EXTRA_BASE_URLS`

Comma-separated further public URLs mise is reached at, e.g. a tailnet name
next to the public one: `https://mise.tail1234.ts.net`. Same rules as
`MISE_BASE_URL` (no path), and each host once. Single sign-on returns to the
URL the sign-in started on, so it works on each of them; register each
one's callback at the provider (see [Single sign-on](#single-sign-on-oidc)).
Each is also a trusted origin for form posts. Links in emails and recipe
share links keep using `MISE_BASE_URL`.

mise tells the URLs apart by the request's `Host` header, so the proxy in
front of an extra URL must pass it through unchanged. A request on any
other host is treated as coming in on `MISE_BASE_URL`.

### `MISE_TRUSTED_PROXIES`

Comma-separated addresses or CIDRs of the proxies in front of mise, e.g.
`127.0.0.1,::1` or `172.16.0.0/12` for a proxy in a Docker network. Only
requests whose direct peer is in this list have their `X-Forwarded-For`
honoured: the client is the rightmost address that is not itself a trusted
proxy. The client address feeds the sign-in and reset rate limits and the
request log, so without this setting every request behind a proxy looks like
it came from the proxy and all users share one rate limit. Leave it empty
when mise is reachable directly: an untrusted `X-Forwarded-For` lets clients
pick their own address.

## Backup

```sh
mise-server backup /var/backups/mise
```

writes `/var/backups/mise/mise-backup-<UTC time>.tar.gz`, e.g.
`mise-backup-20261109T120000Z.tar.gz`, readable by its owner only (it holds
password hashes). It reads the same configuration as `serve` (`MISE_DB`,
`MISE_DATA_DIR`, flags after the directory) and is safe to run while the
server is up: photos uploaded or removed meanwhile are left out or skipped.
It does not run migrations and does not delete older archives. It fails,
rather than writing an empty archive, when the SQLite database does not
exist or was never migrated, so a wrong `MISE_DB` or `MISE_DATA_DIR` shows
up as a failed cron job.

The archive mirrors the data directory:

```
mise.db           SQLite only: a consistent copy, made with VACUUM INTO
images/...        recipe photos
```

The archive leaves out `secret.key`, the key that encrypts stored AI API
keys, so an archive alone can't reveal them. Restoring on a new machine
without it (and without `MISE_SECRET_KEY`) keeps everything but the API key,
which an admin enters again under Settings › AI. To avoid that, back
up `secret.key` separately or set `MISE_SECRET_KEY`.

Keep the archives off the data directory's disk or volume: a lost volume
takes them with it, and a restore replaces the volume's contents. With
Docker, mount a backup directory into the container, writable by uid 65532
(the user mise runs as), and write there:

```sh
docker run -d --name mise -v mise-data:/data -v /srv/mise-backups:/backups ...
docker exec mise /mise-server backup /backups
```

A daily cron job that keeps 30 days:

```sh
0 3 * * * mise-server backup /var/backups/mise && find /var/backups/mise -name 'mise-backup-*.tar.gz' -mtime +30 -delete
```

### Postgres

On Postgres the archive holds only the images, and the command logs a
warning saying so. Back up the database with `pg_dump` alongside it:

```sh
pg_dump -Fc -d "$MISE_DB" -f /var/backups/mise/mise-$(date -u +%Y%m%dT%H%M%SZ).dump
mise-server backup /var/backups/mise
```

`pg_dump` must be at least as new as the server.

## Restore

Restore with the same or a newer version of mise; on start it applies any
migrations the backup predates.

### SQLite

1. Stop the server.
2. Move the old data directory aside. Restoring into a fresh directory makes
   sure no stale `mise.db-wal` or `mise.db-shm` from the old database is left
   next to the restored one.
3. Unpack the archive into the new data directory:

   ```sh
   mv /srv/mise/data /srv/mise/data.old
   mkdir /srv/mise/data
   tar -xzf mise-backup-20261109T120000Z.tar.gz -C /srv/mise/data
   ```

   If `MISE_DB` points somewhere other than `$MISE_DATA_DIR/mise.db`, move
   the old database there aside together with its `-wal` and `-shm` files
   (e.g. `mise.db-wal`, `mise.db-shm`), then move the restored `mise.db` in.
   A stale `-wal` next to the restored file would be replayed into it.
4. Start the server.

With Docker the image has no shell; restore through a throwaway container.
The archive must be outside the volume. If it is in the volume (an older
setup kept backups in `/data/backups`), copy it out first; `docker cp`
works on a stopped container too:

```sh
docker cp mise:/data/backups/mise-backup-20261109T120000Z.tar.gz /srv/mise-backups/
```

The script checks the whole archive, unpacks it next to the current data,
and only then moves the current data into `/data/.old` and the restored
files into place, giving them back to the uid mise runs as. It stops before
touching anything if the archive is damaged or a `/data/.old` from an
earlier restore is still there.

```sh
docker stop mise
docker run --rm -v mise-data:/data -v /srv/mise-backups:/backup:ro \
  -e ARCHIVE=mise-backup-20261109T120000Z.tar.gz alpine sh -euc '
    test ! -e /data/.old
    tar -tzf "/backup/$ARCHIVE" >/dev/null
    rm -rf /data/.restore
    mkdir /data/.restore
    tar -xzf "/backup/$ARCHIVE" -C /data/.restore
    mkdir /data/.old
    find /data -mindepth 1 -maxdepth 1 ! -name .restore ! -name .old -exec mv {} /data/.old/ \;
    mv /data/.restore/* /data/
    rmdir /data/.restore
    chown -R 65532:65532 /data'
docker start mise
```

Once the restored data checks out, remove the old copy:

```sh
docker run --rm -v mise-data:/data alpine rm -rf /data/.old
```

### Postgres

1. Stop the server.
2. Restore the dump into an empty database (or let `--clean` drop the
   existing objects first):

   ```sh
   pg_restore --clean --if-exists --no-owner -d "$MISE_DB" mise-20261109T120000Z.dump
   ```

3. Unpack the images into the data directory:

   ```sh
   tar -xzf mise-backup-20261109T120000Z.tar.gz -C "$MISE_DATA_DIR" images
   ```

4. Start the server.

## Offline use

Signed-in browsers keep copies of the viewer's grocery lists, recipes, cook
mode pages and library, so mise opens without a connection. Items can be
checked off, put back, removed and added offline; the changes wait on the
device and are sent in order when mise is reachable again. Everything else
needs a connection and is greyed out without one. The plan is kept as last
visited.

- **HTTPS is required** for the copies (browsers allow service workers only
  there and on `localhost`). Over plain HTTP the change queue still works
  while a page stays open, but pages do not open offline.
- **What is on the device:** pages and small recipe photos in Cache Storage,
  waiting changes in IndexedDB, both unencrypted and per member and
  household. They are deleted on sign-out, when changing household, and when
  the browser next reaches mise with an ended session. A lost device keeps
  its copies until then, even after its session is revoked: rely on the
  device's own lock.
- **Ended sessions lose waiting changes.** Signing out asks first; a session
  that ended elsewhere cannot.
- **Browsers may delete the data.** iOS does so for sites not used for a
  while; installing mise to the home screen makes that less likely. iOS also
  sends waiting changes only while mise is open.
- **Proxies** must pass the `Mise-*` request and response headers and must
  not cache pages. An error answer without `Mise-Viewer` counts as offline,
  so visitors get their saved copy while mise restarts; 401 and 403 are let
  through for proxies that ask to sign in.
- **After an update** devices renew their copies of recipes 40 at a time while
  mise is in use; until then the old ones keep working.

To turn it off, set `MISE_OFFLINE=false` and restart. The service worker is
then replaced by one that deletes the copies and removes itself the next
time a browser opens mise. Changes still waiting on a device stay there and
are sent as before.

mise remembers the IDs of sent changes for 90 days, so one that is sent
twice counts once.

## Email

With an SMTP server configured, creating an invite for an email address
also emails the link, and people can reset a forgotten password themselves
from the sign-in page; the link is valid for an hour and works once. Without
one, invites are link-only and an admin resets passwords under
Settings › People.

```sh
MISE_SMTP_HOST=smtp.example.com
MISE_SMTP_PORT=587
MISE_SMTP_TLS=starttls
MISE_SMTP_USERNAME=mise@example.com
MISE_SMTP_PASSWORD=...
MISE_SMTP_FROM='mise <mise@example.com>'
```

`MISE_SMTP_TLS` picks how the connection is secured:

| Mode | Usual port | |
|---|---|---|
| `starttls` | 587 | plain connection upgraded with STARTTLS; mise refuses to send if the server does not offer it |
| `tls` | 465 | TLS from the first byte (implicit TLS, "SMTPS") |
| `none` | 25 | no encryption; only for a relay on the same host or a trusted network |

mise verifies the server's certificate in both TLS modes. A relay on the
same trusted network that only has a self-signed certificate (a container
relay that generates one on start) needs `MISE_SMTP_TLS_SKIP_VERIFY=true`;
the connection is then encrypted but not authenticated, so use it only where
nobody can sit between mise and the relay.

Username and password are set together or not at all. `MISE_SMTP_FROM` is
required and must be an address the server lets you send from. Email links
are built from `MISE_BASE_URL` (or the URL stored at setup); without either,
no email is sent.

## Recipe sites

The recipe search also asks recipe websites through their own search. An
admin edits the household's list under Settings › Recipe sites: turn sites
on and off, remove them, and add others (up to 20). Every household starts
with the built-in sites, those in its default language turned on; they
follow the language until an admin saves a choice.

To add a site, enter its address. mise reads its home page to find its
search: the WordPress API, the search it describes for search engines
(schema.org `SearchAction`) or its search form. If it finds none, enter the
address of the site's results with `{query}` in place of the search term,
such as `https://example.com/search?q={query}`. mise then tries the search
and adds the site only when it can read recipes from the results. Sites that
build their results with JavaScript or refuse automated requests cannot be
added, though a recipe's link can still be imported.

Added sites are fetched like recipe links: from public addresses on port 80
or 443 only, redirects included. Except for WordPress sites, only their
first page of results is shown.

## AI import

Recipe links import without a model when the page carries schema.org
recipe data, which most large recipe sites do. Ingredient groups
("Sauce") come along from WP Recipe Maker cards and other mise servers;
other pages import as one list. For other pages and pasted
text an admin connects a model under Settings › AI: the Anthropic
API, an OpenAI-compatible API, or a local Ollama server. With "Look up
your grocery items" on, each such import sends the model the names of the
household's items and their categories, so it can match all ingredients in
one reply. A household whose list is over 8 KB (some 500 items; 4 KB for
Ollama) has the model search the items instead, which takes one more reply.

Ollama's context window has to hold the instructions, the item list, the
page and the reply, and it cuts off what doesn't fit. Its default on
machines with less than 24 GB of video memory, 4096 tokens, is too small
for most pages. Set `OLLAMA_CONTEXT_LENGTH=16384` on the Ollama server, or
32768 for long pages.

Public recipe links of other mise servers import without a model too. The
other server must be reachable from the internet on port 80 or 443 (the
importer refuses private addresses) and run a version that puts recipe data
on its public pages.

`/recipes/import?url=<link>` opens the import form with the link filled in:

- **Desktop:** drag "Import to mise" from the import page to the bookmarks
  bar, then click it on any recipe page.
- **Android:** install mise as an app and share a page to it.
- **iPhone, iPad:** add a Shortcut to the share sheet that URL-encodes the
  page's address and opens the form with it.

The API key is stored encrypted (AES-256-GCM) with a key that mise
generates into `$MISE_DATA_DIR/secret.key` on first start. To manage that
key yourself, set `MISE_SECRET_KEY` to 32 random bytes, base64-encoded:

```sh
openssl rand -base64 32
```

Changing the key makes stored API keys unreadable; the settings page then
asks for them again.

## AI assistant

With a model connected, an admin can also turn on the chat assistant under
Settings › AI. It is off by default. Every member then gets a Chat entry in the
navigation with all their chats: open one to go on with it, start another,
or delete one. To chat next to the page they are on, they tap that entry on
phones, the button at the bottom right on wider screens, and the one at the
top in cook mode. Without JavaScript these lead to the Chat page. The
assistant answers one message per member at a time, and sees only the chat
that message is in. Messages refer to the open recipe or list, and to anything picked with `@`.

- **What it can do:** what the [MCP tools](mcp.md#tools) do, as the member
  who asks. It adds and plans things right away, and small edits such as
  renaming a list, showing what was there before. Before it deletes
  something, replaces a recipe, changes a list item for every recipe, or
  opens a web address the member did not write, it shows the change with
  Confirm and Dismiss.
- **What the model provider gets:** with every message, the household's and
  the member's instructions, the message and the chat so far; the photos in
  it; and what it refers to or the assistant looks up: recipes, the plan,
  lists, and what was cooked, by whom and when. With a local Ollama that
  stays on your network.
- **How it works, for everyone:** Settings › AI › Assistant's instructions
  holds the part of the system prompt that sets its role, tone and way of
  working. Admins can rewrite it and go back to the default. Households that
  never changed it get the default of each new version. mise always adds its
  own rules after it (how the tools work, what an answer may look like, what
  to trust); the page shows them. No prompt can turn off confirmations or
  reach another household: the server decides those.
- **What each member wants it to keep in mind:** allergies, tastes, a kitchen
  without an oven. Everyone writes their own under Settings › Account &
  security or from the Chat page, and the assistant proposes to add what they
  tell it in a chat, which they confirm. mise doesn't show it to
  other members or admins. The assistant can still repeat or paraphrase it in
  what it writes, such as recipes and lists, and an admin controls the
  household's prompt. Before it copies an allergy or illness from it, or
  several words in a row, mise asks the member; names of food in ingredients
  and list items don't count, and a paraphrase is not noticed. It goes to the model provider with each of the member's
  messages, and into backups like everything else. The assistant can miss an
  allergen, so check the labels.
- **New recipes from the web:** it searches the sites that are turned on under
  Settings › Recipe sites, your own additions included, and no others.
- **Photos in messages:** up to four per message, taken with the phone,
  picked or pasted. mise scales them down to 1568 pixels, removes their
  metadata (place and camera) and keeps them in the database, not with the
  recipe photos. Only the member who sent them can see them, and they are
  deleted with the chat; ones that were never sent go after a day. Until then
  they make the database and each of its backups bigger, usually by a few
  hundred kilobytes a photo. The model
  gets the photos of a message again for the next few messages, at most four
  at a time. It needs to read images: if it can't, the chat says so and goes
  on without them. Some servers drop images without an error, and the
  model then answers as if there were none.
- **Photos for recipes:** asked for one, it searches Wikimedia Commons and,
  with a key, Pixabay, and shows what it finds. The member taps the photo to
  use; the model does not see them. mise stores the photo itself, with its
  author, source and licence, which the recipe page and public links show.
  Pixabay has more food photos: get a free key from
  [its API page](https://pixabay.com/api/docs/) and enter it under
  Settings › AI. It is stored encrypted, like the model's key. The search
  words go to these sites, at most three times per message, and they see the
  server's IP address, but nothing else about the household or its members.
- **What mise keeps:** each member's chats, visible to them only, until they
  delete them. Turning the assistant off hides them and keeps them; they are
  back when it is on again. Until then members can still delete them, from
  Settings › Account & security. The same goes for a member's instructions.
  The chats and instructions of a member who was removed from the household
  are deleted after 30 days, unless they were added again. Chats
  are part of backups, so a deleted one stays in the backups made before.
- **Model:** it must support tool calls and streaming, images for photos in
  messages, and needs room for long inputs. Ollama's default context can be too small; raise
  `OLLAMA_CONTEXT_LENGTH`.
- **Proxy:** replies arrive over the live updates stream, which must not be
  buffered.

## Single sign-on (OIDC)

People can also sign in through an OpenID Connect provider (Pocket ID,
Authelia, Keycloak, ...). The password form stays; SSO is an extra
"Sign in with ..." button. Register mise at the provider as a confidential
client:

- Redirect URI: `<MISE_BASE_URL>/auth/oidc/callback`, e.g.
  `https://mise.example.com/auth/oidc/callback`, plus
  `<url>/auth/oidc/callback` for each of `MISE_EXTRA_BASE_URLS`: the
  provider sends the browser back to the host the sign-in started on, whose
  cookies hold the flow. Without a base URL (set or stored at setup) mise
  logs a warning and hides the button.
- Scopes: `openid email profile`. The flow is the authorization code flow
  with PKCE (S256).

Then set `MISE_OIDC_ISSUER` (exactly the `issuer` of the provider's
discovery document), `MISE_OIDC_CLIENT_ID`, the secret as
`MISE_OIDC_CLIENT_SECRET` or in a file named by
`MISE_OIDC_CLIENT_SECRET_FILE`, and optionally `MISE_OIDC_NAME` for the
button label. mise loads the discovery document in the background at
startup and, if the provider is down, retries at each sign-in until it
succeeds, so it starts while the provider is down or slow; SSO sign-ins
then show an error and the password form keeps working. The Content-Security-Policy's `form-action`
lists the origin of the provider's authorization endpoint from discovery
(the issuer's origin until discovery succeeds), since the SSO button is a
form post redirected there.

SSO never creates accounts; invites stay the only way in. Nor does it
match accounts by email address: a provider identity (issuer and subject)
signs in only as the account it is linked to. People link it themselves
on their Account page ("Link"), signed in with their password: mise runs
the provider flow and links the identity to that session's account. An
SSO sign-in with an identity nobody linked is refused with a hint to sign
in with the password and link it. One identity links to one account, and
an account to one identity of the provider. Once linked, the identity
signs in as that account whatever its email becomes. People see and
remove the link on their Account page (only with a password set, so
nobody locks themselves out); removing a member removes their links.
