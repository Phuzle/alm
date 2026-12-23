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

Both should be designed with preview's own plan, once it's clear exactly what it needs.
