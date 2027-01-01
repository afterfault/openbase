# Connect Claude or another hosted assistant

A hosted assistant (Claude on the web, desktop or phone) can't start a
program on your machine, so it needs an OpenBase server it can reach over
HTTPS. This guide connects one to a server you run, on a VPS or on your own
laptop, with a sign-in you approve and can end at any time.

For a coding agent or a script on the same machine as the browser, use
[local mode](../local-mode.md) instead: it needs no server and nothing
public.

## Use case

Some of what you use has no connector: a study portal, a supplier's back
office, a second account. You sign in to it once in an OpenBase browser. From
then on you can ask the assistant, from any device, to look something up or
do something there, and it starts signed in.

## What you need

- OpenBase from the [compose bundle](self-hosting.md#setup-on-one-server),
  on a machine that is on whenever the assistant should work.
- A host name with HTTPS that leads to it. Claude calls it from Anthropic's
  servers, so an address that only works on your network or VPN is not
  enough.

## 1. Give the server a public address

The assistant and you need only a few paths. Publish those and keep the rest
of the API and the dashboard private:

| Path | Used by |
|---|---|
| `/mcp`, `/oauth/*`, `/.well-known/oauth-*` | the assistant, and your browser once to approve it |
| `/handoff/*`, `/live/*` | you, when the assistant asks you to sign in or watch |
| `/v1/x/artifacts/*` | links to files the assistant made (recordings, proofs) |

**On a VPS**, point a DNS name at it and put [Caddy](https://caddyserver.com)
in front. It gets the certificate by itself:

```
browsers.example.com {
	@assistant path /mcp /oauth/* /.well-known/oauth-* /handoff/* /live/* /v1/x/artifacts/*
	handle @assistant {
		reverse_proxy 127.0.0.1:8080
	}
	respond 404
}
```

**On a laptop**, use a tunnel, so nothing on your router has to open. With
[Cloudflare Tunnel](https://developers.cloudflare.com/tunnel/advanced/local-management/configuration-file/)
and a domain on Cloudflare, `config.yml` is:

```yaml
tunnel: TUNNEL_ID
credentials-file: /home/me/.cloudflared/TUNNEL_ID.json
ingress:
  - hostname: browsers.example.com
    path: ^/(mcp$|oauth/|\.well-known/oauth-|handoff/|live/|v1/x/artifacts/)
    service: http://127.0.0.1:8080
  - service: http_status:404
```

Cloudflare's bot protection can block Claude, whose requests come from
Anthropic's servers rather than a browser. If Claude cannot connect, look for
blocked requests in Cloudflare's security events:

- **Bot Fight Mode** covers the whole domain and
  [custom rules cannot make an exception](https://developers.cloudflare.com/bots/get-started/bot-fight-mode/).
  Turn it off, use a domain without it, or allow Claude's addresses with IP
  Access rules.
- **Block AI bots**, and any rule of your own that challenges visitors, must
  leave this host name alone. Claude's connector requests come from the
  [addresses Anthropic publishes](https://platform.claude.com/docs/en/api/ip-addresses).

Cloudflare ends the TLS connection, so it can read what passes through. The
assistant can use the browsers only while the laptop is awake and online.

Reach the rest of the API from the machine itself, or from elsewhere with
`ssh -L 8080:127.0.0.1:8080 your-server`.

## 2. Turn the sign-in on

It is off by default. In the `.env` next to `docker-compose.yml`:

```sh
OPENBASE_PUBLIC_URL=https://browsers.example.com
OPENBASE_OAUTH=on
```

Then `docker compose up -d --wait`. The server refuses to start with
`OPENBASE_OAUTH=on` and a public URL that is plain `http`.

## 3. Make a project for the assistant

An assistant can use everything in the project whose key approves it: every
saved login and every running browser. Give it a project of its own, so it
gets only the logins you put there:

```sh
project=$(docker compose exec -T openbase openbase projects create --name assistant)
docker compose exec -T openbase openbase keys create --project "$project" --name assistant
```

Keep the key it prints. You need it for the next two steps, and deleting it
later cuts off whatever it approved.

## 4. Sign in to your sites

On the server, or on your computer through the `ssh -L` tunnel:

```sh
export OPENBASE_URL=http://127.0.0.1:8080 OPENBASE_API_KEY=<the key>
openbase login https://portal.example.com --context personal
```

A browser on the server opens in a page on your screen. Sign in and press
Done. The login is saved, encrypted, under the name `personal`; run it again
with another URL to add a site.

## 5. Add the connector

In Claude, open
[Customize > Connectors](https://claude.ai/customize/connectors), choose
**Add custom connector** and enter:

```
https://browsers.example.com/mcp?profile=browse
```

`?profile=browse` lists only the tools for using websites. If the dialog asks
for an OAuth client, choose **Register automatically**, and leave the client
ID and secret empty. When you connect, a page on your own server opens.
Check that access goes to `claude.ai`, paste the project key and choose
**Allow**. Claude gets a token of its own and never sees the key.

On Team and Enterprise plans an Owner adds the connector first, and each
member then connects with a key.
([Claude's instructions](https://claude.com/docs/connectors/custom/remote-mcp))

## 6. Tell the assistant about the login

Put this in the project instructions, or say it in the chat:

> For my websites use the OpenBase tools. Start with session_create,
> contextId "personal" and persistContext true. If a site asks for a login or
> a CAPTCHA, call handoff, show me the link, then call wait_for_human.
> Release the session when you are done.

With `persistContext`, what changes in the login is saved when the session
ends. One session at a time can save to a context: a second conversation that
asks for it meanwhile is told which session has it, and can continue in that
browser, end it, or open the login without `persistContext`. A conversation
that stopped without releasing its session keeps the login until the session
goes idle, 30 minutes by default. Saving takes a moment after the release, so a conversation
started straight after another may have to ask again.

If a site signs you out because the server is in another country, send the
session through your own connection with a [home exit](../home-exit.md) and
add `options.egress.exit` to the instructions.

## Is it safe?

What protects you:

- **Nobody gets in without a key or a token.** `/mcp` refuses every other
  request. A token works at `/mcp` only, for one project, for an hour; the
  assistant renews it, and loses access after 30 days without use.
- **Only known apps can ask.** The sign-in sends access to Claude's address,
  to a program on your own computer, or to an address you add yourself. A
  link from a stranger's app is refused before the page asks for a key.
- **Saved logins are encrypted**, and so are recordings and screenshots.
  Only digests of keys and tokens are stored
  ([security model](../security-model.md)).

What it does not protect you from:

- **The assistant acts as you.** On a site you signed in to, it can do what
  you can. A web page can also contain text written to mislead it. Leave
  Claude's approval prompts on for tools that click and type, keep accounts
  you couldn't afford to lose out of the project, and consider
  [holding what it sends](#hold-what-the-assistant-sends) until you approve
  it.
- **The assistant's provider sees the pages it reads**, as with any
  connector.
- **Whoever controls the server controls the logins.** Keep it updated, and
  don't run it on a machine you share.

## Hold what the assistant sends

With [safe actions](../safe-actions.md) you can look over what the assistant
sends before a site gets it: hold every request that changes something in its
project. Do it in this order, because a held project also holds sign-in
forms:

1. Sign in to your sites first, with a `contextId` and `persistContext` true,
   and let the assistant release the session so the logins are saved.
2. Turn the hold on for the project, with the admin key:

   ```sh
   curl -s -X PUT -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" \
     -d '{"mode":"hold"}' http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/safe-actions
   ```

   It applies to sessions started after this, and the assistant cannot turn
   it off.
3. Use the site for a while. Many sites load searches and lists with `POST`,
   so those are held too. Allow the addresses that only read, by name:

   ```sh
   curl -s -X PUT -H "Authorization: Bearer $OPENBASE_ADMIN_KEY" \
     -d '{"mode":"hold","rules":[{"action":"allow","methods":["POST"],"url":"https://mail.example.com/api/search*"}]}' \
     http://127.0.0.1:8080/v1/x/admin/projects/$PROJECT/safe-actions
   ```

   Name whole paths. An address such as `/graphql` that both reads and
   changes things should stay held.

A held request waits two minutes, then is refused. To approve one, open the
handoff link the assistant shows you and enter a project API key, or run
`openbase actions approve` on the server.

## See and end access

```sh
openbase assistants list
openbase assistants revoke ID
```

Revoking ends the access at once and closes the browsers that assistant
opened. The same happens by itself when a token that was already used shows
up again, which is a sign that it leaked. Deleting the key that approved it ends the access too; browsers
already open then close when they go idle. Removing the connector in Claude
does not tell your server, so revoke it here as well.

The same over the API, with the project key: `GET /v1/x/assistants` and
`DELETE /v1/x/assistants/{id}`.

## Other assistants

Any MCP client that supports OAuth with dynamic client registration can use
the same URL. A client on your own computer, such as Claude Code, works as it
is:

```sh
claude mcp add --transport http browsers "https://browsers.example.com/mcp?profile=browse"
```

then `/mcp` in Claude Code to sign in. For another hosted client, add the
redirect address from its documentation to `OPENBASE_OAUTH_REDIRECTS`
([configuration](../configuration.md)). A client that lets you set a header
needs no sign-in: send `Authorization: Bearer <project key>`.

## When it doesn't connect

| What you see | Why |
|---|---|
| The app can't reach the server | Open `https://browsers.example.com/.well-known/oauth-protected-resource/mcp`. It should answer with JSON from outside your network; if not, check the proxy, DNS and `OPENBASE_OAUTH`. |
| "This server does not know the app" | The server's `OPENBASE_SECRET_KEY` changed. Remove the connector and add it again. |
| "That is not an API key of a project" | Use a project key, not the admin key. |
| `invalid_redirect_uri` | Add the client's redirect address to `OPENBASE_OAUTH_REDIRECTS`. |
| Asked to sign in again | 30 days without use, a revoked grant or a deleted key. |
