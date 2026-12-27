# Privacy

This covers alm, its official plugins (such as alm-preview) and their browser
extensions, and the release tooling that publishes them.

## alm and its plugins

alm runs on your own computer. It collects no personal data and sends no
analytics or telemetry anywhere.

- What it stores (aliases, scripts, proxy links, plugin data) stays in your
  config folder, usually `~/.config/alm`.
- It contacts the network only when you ask it to: installing or updating alm
  or a plugin (from GitHub releases), cloning a repository for `alm serve`, or
  whatever a command you run does itself.
- Local addresses such as `*.localhost` are served by alm's proxy on
  127.0.0.1 and never leave your computer.

## Browser extensions

The alm-preview extension (Chrome Web Store item
`ljcdbmhjjdimgnpdkfaaehmmomlnkdee`) collects no personal data and sends
nothing to any remote server.

- It talks only to the alm-preview service on your own computer, at
  `https://preview.localhost` (127.0.0.1), and to the preview pages at
  `*.localhost` addresses that you open.
- It stores, in the browser's local extension storage, the pairing token for
  that local service and your settings. Removing the extension or unpairing
  (`alm pv pair rm` or the popup's Unpair) deletes the token.
- It sets a request header on a tab only when you pick a backend for that tab,
  and only for `*.localhost` addresses.
- No analytics, no tracking, no remote code.

## Release tooling

alm's release workflows use Google's Chrome Web Store API, with an OAuth
client owned by the maintainer, only to upload and publish the maintainers' own
extensions. They ask for no access to anyone else's Google account and store
no user data.

## Questions

https://github.com/phuzle/alm/issues
