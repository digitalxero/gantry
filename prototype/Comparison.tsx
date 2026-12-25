import { useState } from 'react'
import {
  ArrowUpRight,
  Check,
  ChevronDown,
  GalleryHorizontalEnd,
  Grid2X2,
  Monitor,
  PanelsTopLeft,
  PanelLeft,
  RotateCcw,
} from 'lucide-react'
import { brands, identities, useDemo, Dialog, isSite, Wordmark, type Brand } from './ui.tsx'

export function DesignDock() {
  const { route, go, open } = useDemo()
  const [small, setSmall] = useState(false)
  const site = isSite(route)
  if (small)
    return (
      <button
        className="expand-dock"
        aria-label="Show design switcher"
        title="Show design switcher"
        onClick={() => setSmall(false)}
      >
        <GalleryHorizontalEnd size={20} />
        {identities[route.brand].letter}
      </button>
    )
  return (
    <nav className="design-dock" aria-label="Design switcher">
      <button onClick={() => open('compare')} title="Compare all four designs" aria-label="Compare designs">
        <Grid2X2 size={17} />
        <span>Compare designs</span>
      </button>
      <i />
      <div className="dock-options">
        {brands.map((b) => (
          <button
            key={b}
            aria-label={`${identities[b].letter} ${identities[b].name}`}
            title={identities[b].name}
            aria-pressed={b === route.brand}
            onClick={() => go(route.page, route.id, route.item, b)}
          >
            <b>{identities[b].letter}</b> <span>{identities[b].name}</span>
          </button>
        ))}
      </div>
      <i />
      <button title="Website" aria-label="Website" aria-pressed={site} onClick={() => go('home')}>
        <PanelsTopLeft size={16} />
        <span>Website</span>
      </button>
      <button
        title="Admin console"
        aria-label="Admin console"
        aria-pressed={!site}
        onClick={() => go('overview')}
      >
        <PanelLeft size={16} />
        <span>Console</span>
      </button>
      <button aria-label="Hide design switcher" title="Hide switcher" onClick={() => setSmall(true)}>
        <ChevronDown size={16} />
      </button>
    </nav>
  )
}

export function CompareDesigns({ close }: { close: () => void }) {
  const { route, go, open } = useDemo()
  function choose(brand: Brand, console: boolean) {
    go(console ? 'overview' : 'home', undefined, undefined, brand)
  }
  return (
    <Dialog title="Compare Gantry designs" className="comparison" close={close} wide>
      <p>
        All four use the same demo fleet. Switch letters to keep your place, or choose a starting view below.
      </p>
      <div className="concepts">
        {brands.map((b) => {
          const info = identities[b]
          return (
            <section key={b} className={`concept ${b}`}>
              <div className="swatch">
                <Wordmark brand={b} />
                <div className="palette">
                  {info.colors.map((color) => (
                    <span key={color} title={color} style={{ backgroundColor: color }} />
                  ))}
                </div>
              </div>
              <div className="concept-text">
                <h3>
                  {info.letter} / {info.name} {b === route.brand && <Check size={17} aria-label="Current" />}
                </h3>
                <small>{info.type}</small>
                <p>{info.text}</p>
                <div className="actions">
                  <button className="btn outline" onClick={() => choose(b, false)}>
                    <Monitor size={15} /> Website
                  </button>
                  <button className="btn primary" onClick={() => choose(b, true)}>
                    Console <ArrowUpRight size={15} />
                  </button>
                </div>
              </div>
            </section>
          )
        })}
      </div>
      <button className="text-link" onClick={() => open('reset')}>
        <RotateCcw size={15} /> Reset demo fleet
      </button>
    </Dialog>
  )
}
