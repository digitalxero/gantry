// First-party integration of https://www.goatcounter.com/help/pixel.
// No visitor storage, screen/device measurements, or generated identifiers.
;(() => {
  try {
    const script = document.currentScript
    const endpoint = script?.dataset.goatcounter
    const allowed = () =>
      location.protocol === 'https:' &&
      location.hostname === 'gantry.digitalxero.dev' &&
      !location.port &&
      window.top === window.self &&
      !navigator.webdriver &&
      !document.prerendering &&
      ![navigator.doNotTrack, window.doNotTrack, navigator.msDoNotTrack].some(
        (v) => v === '1' || v === 'yes',
      ) &&
      navigator.globalPrivacyControl !== true
    if (!endpoint || !/^https:\/\/[a-z0-9-]+\.goatcounter\.com\/count$/.test(endpoint) || !allowed()) return

    const pages = script.dataset.pages.split(' ')
    const filename = location.pathname === '/' ? 'index.html' : location.pathname.slice(1)
    if (!pages.includes(filename)) return
    const path = '/gantry' + location.pathname
    let referrer = ''
    try {
      const incoming = new URL(document.referrer)
      if (['https:', 'http:'].includes(incoming.protocol)) referrer = incoming.origin
    } catch {
      // Empty or invalid referrers stay empty, rather than falling back to headers.
    }

    // Accept short public marketing labels only; drop URLs, emails, tokens and
    // unrelated query parameters. Operators must never use personal campaign tags.
    const campaign = new URLSearchParams()
    const incoming = new URLSearchParams(location.search)
    for (const key of ['utm_source', 'utm_medium', 'utm_campaign', 'utm_term', 'utm_content', 'ref']) {
      const value = incoming.get(key)?.trim()
      if (
        value &&
        /^[a-z0-9][a-z0-9 _-]{0,63}$/i.test(value) &&
        !/^[a-f0-9-]{24,}$/i.test(value) &&
        !/\d{8}/.test(value)
      )
        campaign.set(key, value.toLowerCase().replace(/ +/g, '-'))
    }

    const send = (name, event = false, landing = false) => {
      if (!allowed()) return
      const params = new URLSearchParams({ p: name, t: name, r: landing ? referrer : '', e: String(event) })
      if (landing && campaign.size) params.set('q', '?' + campaign.toString())
      const url = endpoint + '?' + params
      try {
        if (navigator.sendBeacon?.(url)) return
      } catch {
        // A rejected beacon may still be sent with a credential-free fetch.
      }
      try {
        void fetch(url, {
          mode: 'no-cors',
          credentials: 'omit',
          referrerPolicy: 'no-referrer',
          cache: 'no-store',
          keepalive: true,
        }).catch(() => {})
      } catch {
        // Analytics must never interfere with the page or navigation.
      }
    }

    let counted = false
    const landing = () => {
      if (counted || document.visibilityState !== 'visible') return
      counted = true
      send(path, false, true)
      for (const [key, value] of campaign) send('gantry-' + key.replaceAll('_', '-') + '-' + value, true)
    }
    landing()
    document.addEventListener('visibilitychange', landing)

    const events = new Set(['repo-gitlab', 'repo-github', 'docs', 'discord', 'demo'])
    const classify = (link) => {
      const override = link.closest('[data-analytics]')?.dataset.analytics
      if (override) {
        const name = override.replace(/^gantry-click-/, '')
        return events.has(name) ? name : undefined
      }
      const url = new URL(link.href, location.href)
      if (!['https:', 'http:'].includes(url.protocol)) return
      const host = url.hostname.toLowerCase()
      if (host === 'gitlab.com' && /^\/digitalxero\/gantry(?:\/|$)/i.test(url.pathname)) return 'repo-gitlab'
      if (host === 'github.com' && /^\/(digitalxero|djgilcrease)(?:\/|$)/i.test(url.pathname))
        return 'repo-github'
      if (host === 'discord.gg' || (host === 'discord.com' && /^\/invite(?:\/|$)/i.test(url.pathname)))
        return 'discord'
      if (url.origin === location.origin) {
        const file = url.pathname.slice(1)
        if (file === 'demo.html') return 'demo'
        if (
          ((url.pathname === '/' || file === 'index.html') && url.hash === '#guides') ||
          (pages.includes(file) && !['index.html', 'demo.html'].includes(file))
        )
          return 'docs'
      } else {
        if (/^demo\./.test(host) || /\/(demo|demos)(\/|\.|$)/i.test(url.pathname)) return 'demo'
        if (/^(docs?|guides)\./.test(host) || /\/(docs?|guides|documentation)(\/|\.|$)/i.test(url.pathname))
          return 'docs'
      }
    }
    // One delegated handler shared by the two activation types. A primary click
    // and a middle-button auxclick are disjoint; right clicks never count.
    const click = (event) => {
      try {
        if (
          (event.type === 'click' && event.button !== 0) ||
          (event.type === 'auxclick' && event.button !== 1)
        )
          return
        const link = event.target.closest?.('a[href]')
        if (!link) return
        const name = classify(link)
        if (name) send('gantry-click-' + name, true)
      } catch {
        // Invalid links and blocked analytics are harmless.
      }
    }
    document.addEventListener('click', click, { capture: true, passive: true })
    document.addEventListener('auxclick', click, { capture: true, passive: true })
  } catch {
    // Disabled/unsupported environments keep working without analytics.
  }
})()
