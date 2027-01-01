import { copyFile, mkdir, readFile, writeFile, rm } from 'node:fs/promises'
import { dirname, join, normalize } from 'node:path'
import { renderToStaticMarkup } from 'react-dom/server'
import { createElement } from 'react'
import {
  ArrowDownToLine,
  ArrowRight,
  ArrowUpRight,
  Compass,
  Waypoints,
  GitCompareArrows,
  RadioTower,
} from 'lucide-react'
import { Marked } from 'marked'

const plan = JSON.parse(await readFile('dist/release/plan.json', 'utf8'))
if (!/^v\d+\.\d+\.\d+$/.test(plan.tag) || !/^[a-f0-9]{40}$/.test(plan.commit))
  throw new Error('Missing release plan')
const tag = plan.tag,
  version = tag.slice(1)
const repo = 'https://gitlab.com/digitalxero/gantry'
const release = repo + '/-/releases/' + tag
const downloads = 'https://gitlab.com/api/v4/projects/90742582/packages/generic/gantry/' + tag
const out = 'dist/pages'
await rm(out, { recursive: true, force: true })
await mkdir(out, { recursive: true })
const guides = [
  ['packages', 'Install and verify', 'docs/packages.md'],
  ['start', 'Local sandbox', 'README.md'],
  ['migrate-from-argo-cd', 'Migrate from Argo CD', 'docs/migrate-from-argo-cd.md'],
  ['operations', 'Run a fleet', 'docs/operations.md'],
  ['updates', 'Upgrade Gantry', 'docs/updates.md'],
  ['controller-pki', 'Controller certificates', 'docs/controller-pki.md'],
  ['progressive-delivery', 'A/B and blue/green', 'docs/progressive-delivery.md'],
  ['autoscaling', 'KEDA and HPA', 'docs/autoscaling.md'],
  ['api', 'Fleet API', 'docs/api.md'],
  ['architecture', 'Architecture', 'docs/architecture.md'],
  ['load-testing', 'Load testing', 'docs/load-testing.md'],
  ['benchmarks', 'Benchmarks', 'docs/benchmarks/README.md'],
  ['readiness', 'Release criteria', 'docs/readiness.md'],
]
const { accountCode } = JSON.parse(await readFile('site/analytics.json', 'utf8'))
if (
  typeof accountCode !== 'string' ||
  (accountCode !== '' && !/^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(accountCode))
)
  throw new Error('Invalid GoatCounter accountCode in site/analytics.json')
const endpoint = accountCode ? 'https://' + accountCode + '.goatcounter.com/count' : ''
const analytics = endpoint
  ? '<script defer src="analytics.js" data-goatcounter="' +
    endpoint +
    '" data-pages="index.html demo.html ' +
    guides.map(([slug]) => slug + '.html').join(' ') +
    '"></script>'
  : ''
const privacy = endpoint
  ? '<p class="analytics-privacy">Cookieless analytics by GoatCounter: page views, public campaign labels and selected link clicks. No visitor storage or fingerprinting. Do Not Track and Global Privacy Control are honored.</p>'
  : ''
const policy = (demo = false) =>
  '<meta http-equiv="Content-Security-Policy" content="default-src &#39;none&#39;; script-src &#39;self&#39;; style-src &#39;self&#39;' +
  (demo ? ' &#39;unsafe-inline&#39;' : '') +
  '; img-src &#39;self&#39; data:; font-src &#39;self&#39; data:; connect-src &#39;self&#39;' +
  (endpoint ? ' ' + endpoint : '') +
  '; base-uri &#39;none&#39;; form-action &#39;none&#39;; object-src &#39;none&#39;">' +
  '<meta name="referrer" content="strict-origin">'
const icons = Object.fromEntries(
  Object.entries({
    compass: Compass,
    arrow: ArrowRight,
    external: ArrowUpRight,
    downloadIcon: ArrowDownToLine,
    network: Waypoints,
    diff: GitCompareArrows,
    radio: RadioTower,
  }).map(([name, component]) => [
    name,
    renderToStaticMarkup(createElement(component, { 'aria-hidden': true })),
  ]),
)
const wordmark =
  '<a class="wordmark" href="index.html"><img src="beacon.svg" width="39" height="36" alt=""><span>Gantry</span></a>'
const header =
  '<header class="wrap">' +
  wordmark +
  '<nav aria-label="Main"><a href="index.html#platform">Platform</a><a href="index.html#guides">Docs</a><a href="' +
  repo +
  '">GitLab ' +
  icons.external +
  '</a></nav><a class="button" href="index.html#install">Downloads ' +
  icons.downloadIcon +
  '</a></header>'
const footer =
  '<footer class="wrap">' +
  wordmark +
  '<div class="links"><a href="' +
  release +
  '">' +
  tag +
  '</a><a href="' +
  repo +
  '/-/issues">Issues</a><a href="' +
  repo +
  '/-/blob/main/LICENSE">MIT license</a><a href="notices.txt">Notices</a></div>' +
  privacy +
  '</footer>'
const guideLinks = guides
  .map(([slug, name]) => '<a href="' + slug + '.html">' + name + icons.arrow + '</a>')
  .join('')
const fields = { ...icons, tag, version, header, release, downloads, guides: guideLinks }

async function page(file, title, body) {
  const html =
    '<!doctype html><html lang="en"><head><meta charset="UTF-8">' +
    policy() +
    '<meta name="viewport" content="width=device-width,initial-scale=1"><meta name="theme-color" content="#071c26"><meta name="description" content="Push-driven GitOps for Kubernetes fleets. Preview controller upgrades and validate every deployment in the Beacon console."><title>' +
    title +
    '</title><link rel="icon" href="beacon.svg"><link rel="preload" as="font" type="font/woff2" href="newsreader.woff2" crossorigin><link rel="stylesheet" href="site.css"><script defer src="site.js"></script>' +
    analytics +
    '</head><body>' +
    body +
    footer +
    '</body></html>'
  await writeFile(join(out, file + '.html'), html)
}
const home = (await readFile('site/index.html', 'utf8')).replace(/\{\{(\w+)\}\}/g, (_, name) => {
  if (!Object.hasOwn(fields, name)) throw new Error('Unknown field ' + name)
  return fields[name]
})
await page('index', 'Gantry · GitOps for Kubernetes fleets', home)

for (const [slug, label, file] of guides) {
  const seen = new Set()
  const md = new Marked({
    renderer: {
      heading(token) {
        const words = token.text
          .toLowerCase()
          .replace(/<[^>]+>|[^\p{Letter}\p{Number} _-]/gu, '')
          .trim()
          .replace(/\s+/g, '-')
        let id = words,
          suffix = 0
        while (seen.has(id)) id = words + '-' + ++suffix
        seen.add(id)
        return (
          '<h' +
          token.depth +
          ' id="' +
          id +
          '">' +
          this.parser.parseInline(token.tokens) +
          '</h' +
          token.depth +
          '>'
        )
      },
    },
    walkTokens(t) {
      if (t.type !== 'link' && t.type !== 'image') return
      if (t.href.startsWith('#') || t.href.startsWith('https://') || t.href.startsWith('http://')) return
      const [path, fragment] = t.href.split('#')
      const source = normalize(join(dirname(file), path))
      if (source.startsWith('../')) throw new Error('Unexpected guide path ' + source)
      const local = guides.find((g) => g[2] === source)
      t.href =
        (local ? local[0] + '.html' : repo + '/-/blob/' + plan.commit + '/' + source) +
        (fragment ? '#' + fragment : '')
    },
  })
  const nav =
    '<nav aria-label="Guides"><p class="eyebrow">Guides</p>' +
    guides
      .map(
        ([key, name]) =>
          '<a href="' + key + '.html"' + (slug === key ? ' aria-current="page"' : '') + '>' + name + '</a>',
      )
      .join('') +
    '</nav>'
  let input = await readFile(file, 'utf8')
  if (file === 'README.md') input = input.slice(input.indexOf('# Gantry'))
  if (file === 'docs/packages.md') input = input.replaceAll('0.1.0', version)
  const content = (await md.parse(input))
    .replaceAll('<pre>', '<pre tabindex="0">')
    .replaceAll('<table>', '<table tabindex="0">')
  await page(
    slug,
    label + ' · Gantry',
    header + '<main class="manual wrap">' + nav + '<article>' + content + '</article></main>',
  )
}

for (const [from, to] of [
  ['site/site.css', 'site.css'],
  ['site/site.js', 'site.js'],
  ['assets/marks/beacon.svg', 'beacon.svg'],
  ['prototype/art/beacon.webp', 'beacon.webp'],
  ['test-results/runtime/updates.png', 'beacon-console.png'],
  ['internal/gantry/web/licenses.txt', 'notices.txt'],
  [
    'node_modules/@fontsource-variable/newsreader/files/newsreader-latin-wght-normal.woff2',
    'newsreader.woff2',
  ],
  [
    'node_modules/@fontsource-variable/public-sans/files/public-sans-latin-wght-normal.woff2',
    'public-sans.woff2',
  ],
  ['node_modules/@fontsource/ibm-plex-mono/files/ibm-plex-mono-latin-400-normal.woff2', 'plex.woff2'],
])
  await copyFile(from, join(out, to))

// Transform only the public Pages copy. The standalone offline study and the
// embedded product console never receive analytics or this website policy.
let demo = await readFile('dist/console.html', 'utf8')
for (const [tag, file, replacement] of [
  ['style', 'demo.css', '<link rel="stylesheet" href="demo.css">'],
  ['script', 'demo.js', '<script defer src="demo.js"></script>'],
]) {
  const match = demo.match(new RegExp('<' + tag + '>([\\s\\S]*?)</' + tag + '>'))
  if (!match) throw new Error('Missing public demo ' + tag)
  await writeFile(join(out, file), match[1])
  demo = demo.replace(match[0], replacement)
}
demo = demo
  .replace('<head>', '<head>' + policy(true))
  .replace('</head>', analytics + '</head>')
  .replace('</body>', (privacy ? '<footer>' + privacy + '</footer>' : '') + '</body>')
await writeFile(join(out, 'demo.html'), demo)
if (endpoint) await copyFile('site/analytics.js', join(out, 'analytics.js'))
console.log('Built Gantry ' + tag + ' with ' + guides.length + ' guides in ' + out)
