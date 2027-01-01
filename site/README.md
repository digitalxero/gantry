# Website analytics

Analytics is **enabled** on the production website using the shared hosted
GoatCounter account `digitalxero` at <https://digitalxero.goatcounter.com/>.
The public account code is configured in [`site/analytics.json`](analytics.json).
Use that same code on all four Digitalxero sites. No API token or secret is needed.
Rebuild the site normally (`task site`); the Pages build adds the first-party
`analytics.js` script, a footer privacy note, and a CSP `connect-src` permission
for exactly `https://<code>.goatcounter.com/count`. Setting the code back to `""`
removes all three, including the analytics asset. Account codes are validated at
build time. No third-party script is loaded; `script-src` remains `'self'`.

Only the public Pages output is instrumented, including generated guides and
the public demo page. The console shipped in Gantry, embedded apps and standalone
offline design studies are unchanged. The public demo's existing bundled script
and stylesheet become local assets; its inline React style attributes still need
`style-src 'unsafe-inline'`. Analytics itself has no inline code or styles.

The first-party script uses GoatCounter's documented [`/count` parameters](https://www.goatcounter.com/help/pixel)
(`p`, `t`, `r`, `e`, `q`), with `sendBeacon` and a credential-free, nonblocking fetch
fallback. Page paths have the `/gantry/` prefix so the shared dashboard can
[distinguish sites](https://www.goatcounter.com/help/domains). Each document gets
one initial pageview, without fragment or query string. Hash changes inside the
demo do not produce more pageviews. Events are separate from pageviews.

For landing attribution, `r` is explicitly the incoming `document.referrer`
**origin**, including Hacker News, Reddit and Lobsters; its path, query and
fragment are discarded. Outgoing browser referrers are limited to origins too.
Newsletters often provide no referrer. Use links such as:

```
https://gantry.digitalxero.dev/?utm_source=newsletter&utm_campaign=launch
```

Only `utm_source`, `utm_medium`, `utm_campaign`, `utm_term`, `utm_content` and `ref`
are forwarded in `q` on the landing pageview. Per GoatCounter's
[campaign documentation](https://www.goatcounter.com/help/campaigns),
`utm_campaign` creates a Campaigns widget entry and `utm_source` (or `ref`) gives
its source, falling back to the referrer. The other UTM dimensions are not native
campaign fields, so each accepted parameter also gets **one landing event**,
such as `gantry-utm-medium-social`, `gantry-utm-content-header`, or
`gantry-ref-partner`. View these under dashboard events. They are not re-sent on
clicks or carried between pages. The first value of a repeated parameter wins.

Use public marketing labels of at most 64 characters: letters, digits, spaces,
underscores and hyphens. Values are lowercased and spaces become hyphens. Other
values, long hexadecimal/UUID-like values and runs of eight or more digits are
dropped. Unrelated parameters, fragments, clicked URLs, link text and page titles
are never sent. Do not put emails, credentials, personal identifiers or private
data in campaign labels; a character allowlist cannot identify every secret.

One delegated handler supports dynamic anchors, primary/keyboard activation and
middle clicks. Events are `gantry-click-repo-gitlab`, `gantry-click-repo-github`,
`gantry-click-docs`, `gantry-click-discord` and `gantry-click-demo`. Gantry GitLab
links, the Digitalxero and djgilcrease GitHub organizations/mirrors, local guides,
`index.html#guides`, `demo.html`, common external docs/demo URLs and Discord invites
are recognized. For other external URLs, set `data-analytics="docs"` or
`data-analytics="demo"` on the anchor (or its ancestor). All five suffixes and full
event names are accepted overrides; other values suppress tracking on that link.
No navigation is delayed or prevented.

Tracking runs only on HTTPS at the exact `gantry.digitalxero.dev` host, without a
custom port, in a top-level visible document. Local files, previews, automation,
iframes and prerendered documents send nothing. Do Not Track and Global Privacy
Control are checked before every send. There are no cookies, visitor identifiers,
screen/device measurements, fingerprinting or persistent browser storage in this
integration, and no consent banner. GoatCounter still receives the ordinary IP
address and user-agent of a network request; its hosted data handling is described
in [GoatCounter's privacy policy](https://www.goatcounter.com/privacy).

`npm test` checks the client with mocked network calls. `task site` also checks
disabled/enabled Pages builds and browser requests against local fixtures; test
account codes are fixtures and no requests reach GoatCounter.
