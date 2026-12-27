# Plugins for alm: decisions

**Everything alm has today is core and always there:** aliases, scripts, `serve`, `proxy`, MCP, Siri shortcuts and the examples. A plugin adds something on top. The contract for authors is in [docs/plugins.md](docs/plugins.md).

## What a plugin is

A separate program, `alm-NAME`, with a `plugin.json`. Anything compiled into alm is simply a core feature.

- `alm plugins install` puts it in `~/.config/alm/plugins/NAME/`. alm doesn't search `PATH`, which would run anything named `alm-…` without a version or dependency check.
- A bare name means `github.com/phuzle/alm-NAME`. Anyone else's plugin needs its full address, and alm asks first.
- Core commands always win, so a plugin can't replace `serve`.
- A broken or outdated plugin is reported in `alm plugins ls` and never stops alm or other plugins.

Not built yet: a list of plugins you could install in `alm plugins ls`. It makes sense once there is one.

## Why serve and proxy stay in core

They add 1.4 MB to a 10.1 MB binary. As three programs, the total would be 23.9 MB, and upgrading would have to download the proxy before local names worked again.

## preview is a plugin

It should live in its own repo, `phuzle/alm-preview`, and install with `alm plugins install preview`.

**Better for alm:**

- Most people who want aliases don't need per-worktree stacks, Keycloak or a browser extension.
- preview's design will change often. alm can stay stable meanwhile.
- alm's tests, releases and security surface stay small.

**Better for preview:**

- It releases whenever it needs to, together with its browser extension.
- It can use any language and any dependencies. alm uses only Go's standard library.
- `serve` and `proxy` are in every alm, so it needs no other plugins.

**What it costs:** a second download of about 7 MB if it's in Go, and it can use alm only through its commands, not its internals.

**What belongs in alm:** general features preview needs, which others can use too.

1. **Routing by header in `alm proxy`.** One name leads to different servers depending on a request header. The proxy owns ports 80 and 443, so only it can do this.
2. **Changing a group of links in one step**, so a stack's links appear and disappear together.

The design for both is below.

---

# Rules and groups in `alm proxy`

**Status: approved on 24 Dec 2026 and built, for v0.11.0.** Asked for by the preview plugin (its R1–R6), but general: nothing in it knows about previews.

## Rules: one name, several servers (R1–R3)

A link has a default target, as today. A rule sends some of its requests elsewhere.

```sh
alm proxy web shop.localhost                                     # the default, as today
alm proxy payments shop.localhost/api/pay                        # by path
alm proxy web-b shop.localhost --if-header 'X-Preview: b'        # by header
alm proxy web-b shop.localhost --if-cookie preview=b             # by cookie
alm proxy rm shop.localhost/api/pay                              # that rule only
alm proxy rm shop.localhost                                      # the link and all its rules
```

- **Targets** are the same as for links: a serve instance, a container or a port, looked up again on each request.
- **Conditions can be combined.** All of them must match.
- **Paths** match whole parts: `/api` covers `/api` and `/api/x`, not `/apix`. The server gets the full path.
- **Headers and cookies** match one exact value. Header names ignore case. The header is passed on, so a frontend's own server can forward it to the next name.
- **When several rules match**, the longest path wins, then the one with a header, then the one with a cookie. The order they were added in never matters. Two rules that still tie are refused when added.
- **A rule needs a link.** A name with no default target is refused.
- **If a rule's server is down, the request fails** with a page naming it. It never falls back to the default, which would quietly show the wrong version.
- **WebSockets follow the same rules**, so a dev server's live reload reaches the same server as its page.
- **Caching:** for names with header or cookie rules, the proxy adds `Vary` to responses. Otherwise the browser could reuse one version's files for another. Checked in Chrome on 25 Dec 2026 with a header added by a real extension: two tabs on one address never got each other's cached files.

Pages on one name share cookies, storage and service workers, whichever server answers. Rules can't change that. Use separate names to keep logins apart.

## Groups: several links in one step (R4)

```sh
alm proxy apply shop-feat-a < links.json     # make the group exactly this
alm proxy rm --group shop-feat-a
```

```json
{ "links": [
  { "host": "shop.localhost", "source": "docker", "target": "shop-web-1:8080" },
  { "host": "shop.localhost", "path": "/api/pay", "source": "docker", "target": "pay-api-1:8080" },
  { "host": "shop.localhost", "header": { "name": "X-Preview", "value": "b" }, "source": "port", "target": "5173" }
] }
```

- `apply` adds, changes and removes whatever is needed, in one save. A request sees the old group or the new one, never half of each. Any mistake in the list changes nothing.
- An empty list removes the group.
- DNS setup that needs a password happens before the save, so cancelling it changes no links.
- **A group can't take what isn't its own.** If a link or rule belongs to another group, or was made by hand, `apply` fails and names the owner. `--take=HOST` moves that one name on purpose, and can be repeated. There is no way to take everything.
- A group can add rules to a link owned by someone else. If that link is removed, its rules go too, and alm prints which groups lost rules.
- Containers don't have to exist yet, so links can be made before a stack starts.

## Listing (R5)

`alm proxy ls --json` stays a list of links with the fields it has now. Each link gains `group` and `rules`, and each rule has its conditions, `group`, `source`, `target`, `addr` and `status`. The table shows rules under their link.

`alm proxy ls --group NAME` lists only the links and rules of one group, and checks only their servers. A plain `ls` checks every server, which is slow for something that runs often.

The MCP tools `alm_proxy_link`, `alm_proxy_unlink` and `alm_proxy_list` get the same options. `apply` stays command-line only.

## Forwarded headers (R6)

Checked by sending forged values through the proxy. The README promises:

| Header | Value |
| --- | --- |
| `Host` | the name in the address bar, or `localhost:PORT` with `--host-header=target` |
| `X-Forwarded-Host` | always the name in the address bar |
| `X-Forwarded-Proto` | `https` or `http`, as the browser used |
| `X-Forwarded-For` | the caller's address, normally `127.0.0.1` |

Values a client sends for the last three are replaced, and `Forwarded` is removed. **One fix:** `X-Forwarded-Port` was passed through, so a client could forge it, and Keycloak reads it. The proxy now drops it.

A test holds all of this in place.

## The running proxy must understand rules

In v0.11.0, upgrading alm didn't restart the proxy in the background. On 24 Dec 2026, alm was v0.10.0 here while the running proxy was still v0.9.0. An old proxy would ignore rules and send everything to the default, with no error.

- The proxy records its version when it starts, and `alm proxy status` shows it.
- Adding a rule restarts an older proxy first. Open connections drop for a moment; browsers and dev servers reconnect.
- Plain links and groups without rules work with an old proxy, so they never cause a restart.

**Since then, the proxy switches by itself.** It looks at its own program file every 30 seconds. When the file has been replaced by an alm that runs, it waits until no request is open and becomes the new program, with the same process id.

- Connections that never end, like live reload, hold it back for at most 12 hours. Cutting them makes some pages reload, which could lose what was typed.
- An alm that doesn't run is ignored, and the log says so.
- On Linux, a new file isn't allowed to use ports 80 and 443 until an administrator says so. The proxy checks first and stays on the old version, instead of stopping.

`routes.json` keeps its format: rules are stored inside their link. alm v0.10.0 keeps them when it changes the file; v0.9.0 and older drop them.

A plugin that uses rules or groups sets `"alm": "0.11.0"`.

**Left out:** wildcard names, matching by pattern, rewriting paths, and connections from the Docker bridge. None is needed yet.

# When a link was last used

**Status: approved on 25 Dec 2026 and built, for v0.13.0.** Asked for by the preview plugin (its R7), so it can put idle previews to sleep. The README has the fields and how to read them.

- The proxy counts in memory and saves to `activity.json` every 10 seconds if something changed, and when it stops. `alm proxy ls` reads that file, but only while a proxy that keeps it is running.
- A request counts once a server answers it. The page for a server that is down reloads every 2 seconds, and counting that would keep a sleeping preview awake.
- `trackedSince` is there for links nobody ever opened. Without it, "never used" and "not known" would look the same.
- There is no access log. Times and counts are enough, and they don't record what someone looked at.

# HTTP/2 for browsers

**Status: built on 27 Dec 2026, for v0.14.0.** Asked for by the preview plugin (its R8), whose web app keeps several streams open.

- Browsers allow about 6 HTTP/1.1 connections per address, over all tabs. In Chrome, a page with 12 event streams got only 6 of them, and its next request hung. With HTTP/2 all 12 worked.
- Browsers open WebSockets on a separate HTTP/1.1 connection, so nothing changes for them.
- Streams needed no change: Go's proxy passes on event streams and answers of unknown length at once, and alm sets no time limit on them. A test keeps it that way.
- An open stream is an open request, so the proxy puts off switching to an upgraded alm while one is open, for up to 12 hours.
