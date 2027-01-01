import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { test } from 'node:test'

const source = readFileSync('site/analytics.js', 'utf8')
const pages = 'index.html demo.html start.html migrate-from-argo-cd.html'

function client(options: Record<string, any> = {}) {
  const calls: { url: URL; transport: string; options?: any }[] = []
  const listeners = new Map<string, Function>()
  const document = {
    currentScript: {
      dataset: { goatcounter: options.endpoint ?? 'https://analytics-test.goatcounter.com/count', pages },
    },
    referrer: options.referrer ?? '',
    visibilityState: 'visible',
    addEventListener: (type: string, handler: Function) => {
      assert.ok(!listeners.has(type), 'only one delegated listener per event type')
      listeners.set(type, handler)
    },
    ...options.document,
  }
  const navigator = {
    sendBeacon(url: string) {
      if (options.beaconThrows) throw new Error('blocked')
      if (options.beaconFalse) return false
      calls.push({ url: new URL(url), transport: 'beacon' })
      return true
    },
    ...options.navigator,
  }
  const location = new URL(options.url ?? 'https://gantry.digitalxero.dev/')
  const window: any = { ...options.window }
  window.self = window
  window.top = options.frame ? {} : window
  const context = vm.createContext({
    document,
    navigator,
    window,
    location,
    URL,
    URLSearchParams,
    fetch: (url: string, settings: any) => {
      calls.push({ url: new URL(url), transport: 'fetch', options: settings })
      return options.fetchRejects ? Promise.reject(new Error('offline')) : Promise.resolve()
    },
  })
  vm.runInContext(source, context)
  const click = (href: string, type = 'click', button = 0, override?: string) => {
    const link = {
      href,
      closest: () => (override === undefined ? undefined : { dataset: { analytics: override } }),
    }
    const event = { type, button, target: { closest: () => link }, defaultPrevented: false }
    listeners.get(type)?.(event)
    assert.equal(event.defaultPrevented, false)
  }
  return { calls, document, navigator, listeners, click }
}

test('analytics is inert without an endpoint, off production, under privacy signals or automation', () => {
  for (const options of [
    { endpoint: '' },
    { endpoint: 'https://attacker.example/count' },
    ...[
      'http://gantry.digitalxero.dev/',
      'https://gantry.digitalxero.dev:444/',
      'https://preview.gantry.digitalxero.dev/',
      'https://gantry.digitalxero.dev.evil.test/',
      'http://localhost/',
      'http://127.0.0.1/',
      'https://gantry.example.test/',
      'file:///tmp/index.html',
      'https://gantry.digitalxero.dev/private-token',
    ].map((url) => ({ url })),
    ...[
      { doNotTrack: '1' },
      { doNotTrack: 'yes' },
      { msDoNotTrack: '1' },
      { globalPrivacyControl: true },
      { webdriver: true },
    ].map((navigator) => ({ navigator })),
    { window: { doNotTrack: '1' } },
    { frame: true },
    { document: { prerendering: true } },
  ]) {
    const { calls, click } = client(options)
    click('https://gitlab.com/digitalxero/gantry')
    assert.equal(calls.length, 0, JSON.stringify(options))
  }
})

test('one prefixed pageview with an explicit origin referrer, no query/fragment/title/device data', () => {
  for (const host of ['news.ycombinator.com', 'www.reddit.com', 'lobste.rs']) {
    const c = client({
      url: 'https://gantry.digitalxero.dev/start.html?token=private#secret',
      referrer: `https://${host}/private?token=secret`,
    })
    c.listeners.get('visibilitychange')?.()
    c.listeners.get('visibilitychange')?.()
    assert.equal(c.calls.length, 1)
    assert.deepEqual(Object.fromEntries(c.calls[0].url.searchParams), {
      p: '/gantry/start.html',
      t: '/gantry/start.html',
      e: 'false',
      r: `https://${host}`,
    })
  }
  assert.equal(client().calls[0].url.searchParams.get('r'), '')
  assert.equal(client({ referrer: 'data:text/plain,secret' }).calls[0].url.searchParams.get('r'), '')
})

test('all UTM fields and ref have bounded, visible landing events; only allowlisted labels reach q', () => {
  const params = new URLSearchParams({
    utm_source: 'Newsletter',
    utm_medium: 'Email',
    utm_campaign: 'Winter Launch',
    utm_term: 'git ops',
    utm_content: 'header',
    ref: 'partner',
    token: 'private',
    email: 'person@example.com',
    campaign: 'unlisted',
  })
  params.append('utm_source', 'second')
  const c = client({ url: 'https://gantry.digitalxero.dev/?' + params })
  assert.equal(c.calls.length, 7)
  const q = new URLSearchParams(c.calls[0].url.searchParams.get('q')!)
  assert.deepEqual(Object.fromEntries(q), {
    utm_source: 'newsletter',
    utm_medium: 'email',
    utm_campaign: 'winter-launch',
    utm_term: 'git-ops',
    utm_content: 'header',
    ref: 'partner',
  })
  assert.deepEqual(
    c.calls.slice(1).map((r) => r.url.searchParams.get('p')),
    [
      'gantry-utm-source-newsletter',
      'gantry-utm-medium-email',
      'gantry-utm-campaign-winter-launch',
      'gantry-utm-term-git-ops',
      'gantry-utm-content-header',
      'gantry-ref-partner',
    ],
  )
  c.click('https://gantry.digitalxero.dev/index.html#guides')
  assert.equal(c.calls.length, 8)
  assert.ok(
    c.calls
      .slice(1)
      .every(
        (r) =>
          r.url.searchParams.get('e') === 'true' &&
          !r.url.searchParams.has('q') &&
          r.url.searchParams.get('r') === '',
      ),
  )
  for (const value of [
    'person@example.com',
    'https://private.example/path',
    'a'.repeat(65),
    '123456789',
    '12345678-abcd-1234-abcd-123456789abc',
    'line\nbreak',
    'secret?token=x',
  ]) {
    const bad = client({ url: 'https://gantry.digitalxero.dev/?' + new URLSearchParams({ utm_term: value }) })
    assert.equal(bad.calls.length, 1, value)
    assert.equal(bad.calls[0].url.searchParams.has('q'), false)
  }
})

test('dynamic, nested, primary, keyboard, modified and middle activations use fixed click names once', () => {
  const c = client()
  for (const [url, suffix] of [
    ['https://gitlab.com/digitalxero/gantry/-/issues', 'repo-gitlab'],
    ['https://github.com/digitalxero', 'repo-github'],
    ['https://github.com/djgilcrease/gantry', 'repo-github'],
    ['https://gantry.digitalxero.dev/index.html#guides', 'docs'],
    ['https://gantry.digitalxero.dev/#guides', 'docs'],
    ['https://gantry.digitalxero.dev/migrate-from-argo-cd.html#pilot', 'docs'],
    ['https://gantry.digitalxero.dev/demo.html#/beacon/clusters', 'demo'],
    ['https://discord.gg/example', 'discord'],
    ['https://discord.com/invite/example', 'discord'],
    ['https://docs.example.test/start', 'docs'],
    ['https://example.test/documentation/start', 'docs'],
    ['https://demo.example.test/', 'demo'],
    ['https://example.test/demo.html', 'demo'],
  ]) {
    const before = c.calls.length
    c.click(url)
    c.click(url, 'auxclick', 1)
    c.click(url, 'click', 1)
    c.click(url, 'auxclick', 2)
    assert.equal(c.calls.length, before + 2, url)
    assert.equal(c.calls.at(-1)!.url.searchParams.get('p'), 'gantry-click-' + suffix)
  }
  for (const name of ['docs', 'demo', 'discord', 'repo-gitlab', 'gantry-click-repo-github']) {
    c.click('https://example.test/custom', 'click', 0, name)
    assert.equal(
      c.calls.at(-1)!.url.searchParams.get('p'),
      name.startsWith('gantry-') ? name : 'gantry-click-' + name,
    )
  }
  const before = c.calls.length
  for (const url of [
    'https://gitlab.com/digitalxero/gantry-evil',
    'https://github.com/digitalxero-evil/repo',
    'https://discord.com/channels/x',
    'mailto:person@example.com',
    'https://gantry.digitalxero.dev/index.html#install',
  ])
    c.click(url)
  c.click('https://gitlab.com/digitalxero/gantry', 'click', 0, 'private-event')
  assert.equal(c.calls.length, before)
})

test('wait for a visible landing once and recheck opt-outs before every send', () => {
  const c = client({ document: { visibilityState: 'hidden' } })
  assert.equal(c.calls.length, 0)
  c.document.visibilityState = 'visible'
  c.listeners.get('visibilitychange')?.()
  c.listeners.get('visibilitychange')?.()
  assert.equal(c.calls.length, 1)
  c.navigator.globalPrivacyControl = true
  c.click('https://gitlab.com/digitalxero/gantry')
  assert.equal(c.calls.length, 1)
})

test('beacon rejection or failure uses one credential-free keepalive fetch; network failure is harmless', async () => {
  for (const options of [
    { beaconFalse: true },
    { beaconThrows: true },
    { navigator: { sendBeacon: undefined } },
    { beaconFalse: true, fetchRejects: true },
  ]) {
    const c = client(options)
    assert.equal(c.calls.length, 1)
    assert.equal(c.calls[0].transport, 'fetch')
    assert.deepEqual(JSON.parse(JSON.stringify(c.calls[0].options)), {
      mode: 'no-cors',
      credentials: 'omit',
      referrerPolicy: 'no-referrer',
      cache: 'no-store',
      keepalive: true,
    })
  }
  await new Promise((resolve) => setImmediate(resolve))
})
