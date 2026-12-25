import { useState } from 'react'
import {
  ArrowRight,
  ArrowUpRight,
  ArrowDown,
  Box,
  ChevronDown,
  Menu,
  X,
  Waypoints,
  GitCompareArrows,
  RadioTower,
  ShieldCheck,
  Users,
  Network,
  GitCommitHorizontal,
  CircleCheck,
  Webhook,
  Container,
  Compass,
  KeyRound,
  Cable,
  Tags,
  ScanSearch,
} from 'lucide-react'
import { HomeButton, useDemo, Wordmark } from '../ui.tsx'
import { Harbor } from '../art/Harbor.tsx'
import { Blueprint } from '../art/Blueprint.tsx'
import { Conveyor } from '../art/Conveyor.tsx'
import beacon from '../art/beacon.webp'
import crane from '../art/yard.webp'
import { defaultId, findCluster } from '../model.ts'
import { initialView } from '../labels.ts'
import { shippingView } from '../shipping.ts'

function SiteHeader() {
  const { go, route, open } = useDemo()
  const [expanded, setExpanded] = useState(false)
  return (
    <header className="site-header">
      <div className="site-width header-row">
        <HomeButton site />
        <nav className={expanded ? 'site-nav expanded' : 'site-nav'} aria-label="Website navigation">
          <button
            onClick={() => {
              setExpanded(false)
              go('home', 'platform')
            }}
          >
            Platform
          </button>
          <button
            onClick={() => {
              setExpanded(false)
              go('home', 'enterprise')
            }}
          >
            Enterprise
          </button>
          <button
            onClick={() => {
              setExpanded(false)
              go('guide')
            }}
            aria-current={route.page === 'guide' ? 'page' : undefined}
          >
            Docs
          </button>
          <button
            className="mobile-login"
            onClick={() => {
              setExpanded(false)
              open('login')
            }}
          >
            Sign in
          </button>
        </nav>
        <div className="site-tools">
          <button className="desktop-login" onClick={() => open('login')}>
            Sign in
          </button>
          <button className="btn nav-cta" onClick={() => go('overview')}>
            Open console
            <ArrowUpRight size={17} />
          </button>
          <button
            className="menu-toggle icon-button"
            aria-label="Toggle site menu"
            aria-expanded={expanded}
            onClick={() => setExpanded(!expanded)}
          >
            {expanded ? <X /> : <Menu />}
          </button>
        </div>
      </div>
    </header>
  )
}

function BeaconHero() {
  const { go } = useDemo()
  return (
    <div className="beacon-hero site-width">
      <h1>Every cluster in sight.</h1>
      <p>
        Guide Kubernetes deployments from one map. Follow every Git push, preview controller upgrades and roll
        out a change to a single cluster.
      </p>
      <div className="hero-actions">
        <button className="btn primary" onClick={() => go('overview')}>
          <Compass /> Open the fleet map
        </button>
        <button className="btn outline" onClick={() => go('home', 'platform')}>
          How it works <ArrowDown />
        </button>
      </div>
    </div>
  )
}

const features = [
  {
    icon: Waypoints,
    title: 'Independent controllers',
    description: 'One per cluster, with its own version and upgrade schedule.',
    heading: 'Give each cluster its own controller.',
    body: 'Keep production on its current version while you try a candidate in staging. Open a cluster to see its apps, active replica and revision history.',
    action: 'Explore clusters',
    page: 'clusters',
  },
  {
    icon: GitCompareArrows,
    title: 'Upgrade previews',
    description: 'Catch changed manifests and missing environment variables.',
    heading: 'See the effects before you upgrade.',
    body: 'Compare the same chart revision under two controller versions. A required variable is missing in this example, so the rollout stops until the values are pinned.',
    action: 'Review an upgrade',
    page: 'upgrade',
  },
  {
    icon: RadioTower,
    title: 'Push to deploy',
    description: 'Route Git events directly to the clusters that need them.',
    heading: 'Follow a push all the way to the cluster.',
    body: 'A webhook starts the delivery. The event bus retains it until the target acknowledges it. Pause a cluster and send another push to see what happens while it’s away.',
    action: 'Try a Git push',
    page: 'deliveries',
  },
] as const

function Platform() {
  const { go, route, fleet } = useDemo()
  const [selected, setSelected] = useState(0)
  const active = features[selected]
  return (
    <section className="site-platform" id="platform" aria-label="Platform">
      <div className="feature-boundary">
        <div className="site-width feature-row">
          {features.map(({ icon: Icon, title, description }, i) => (
            <button
              className="feature"
              key={title}
              aria-pressed={i === selected}
              onClick={() => {
                setSelected(i)
                document
                  .getElementById('feature-focus')
                  ?.scrollIntoView({ block: 'center', behavior: 'instant' })
              }}
            >
              <span className="feature-icon">
                <Icon size={25} />
              </span>
              <span>
                <strong>{title}</strong>
                <span>{description}</span>
              </span>
            </button>
          ))}
        </div>
      </div>
      <div className="site-width feature-story" id="feature-focus">
        <div>
          <h2>{active.heading}</h2>
          <p>{active.body}</p>
          <button
            className="text-link"
            onClick={() => go(active.page, active.page === 'upgrade' ? defaultId : undefined)}
          >
            {active.action}
            <ArrowRight />
          </button>
        </div>
        <div className="story-illustration" aria-live="polite">
          {selected === 0 && route.brand === 'yard' ? (
            <img src={crane} alt="Gantry raising a single shipping container" />
          ) : selected === 0 ? (
            <div className="story-graphic">
              {['dev-south', 'staging-us', 'prod-us-east'].map((id) => (
                <div key={id}>
                  <Box />
                  <b>{id}</b>
                  <code>v{findCluster(fleet, id).version}</code>
                </div>
              ))}
            </div>
          ) : selected === 1 ? (
            <div className="story-graphic diagram-diff">
              <div>
                <GitCompareArrows />
                checkout-api
              </div>
              <code>
                {' '}
                env:
                <br /> - name: LOG_LEVEL
              </code>
              <code>
                − - name: SERVER_PORT
                <br />− - name: SESSION_STORE
              </code>
              <small>Upgrade blocked by two removals</small>
            </div>
          ) : (
            <div className="story-graphic">
              {[
                [GitCommitHorizontal, 'Commit received'],
                [Webhook, 'Event routed'],
                [CircleCheck, 'Cluster acknowledged'],
              ].map(([Icon, name], i) => {
                const Image = Icon as typeof Webhook
                return (
                  <div key={i}>
                    <Image />
                    <b>{name as string}</b>
                    <span>{['Git', 'Bus', 'staging-us'][i]}</span>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    </section>
  )
}

function Enterprise() {
  const { go } = useDemo()
  return (
    <section className="enterprise" id="enterprise">
      <div className="site-width">
        <h2>Who can ship, and where?</h2>
        <div>
          <button onClick={() => go('access')}>
            <Users />
            Sign in with OIDC or SAML <ArrowUpRight />
          </button>
          <button onClick={() => go('access')}>
            <ShieldCheck />
            Scope actions by team and cluster <ArrowUpRight />
          </button>
          <button onClick={() => go('reliability')}>
            <Network />
            Test high availability <ArrowUpRight />
          </button>
          <button onClick={() => go('audit')}>
            <GitCommitHorizontal />
            Trace changes in the audit log <ArrowUpRight />
          </button>
        </div>
      </div>
    </section>
  )
}

const topics = [
  {
    id: 'fleet',
    name: 'Fleet basics',
    icon: Container,
    heading: 'One console, independent clusters',
    body: 'A cluster runs its own controller. The shared dashboard shows its apps, version, health and delivery state. A controller upgrade always names one destination.',
    steps: [
      'Open the fleet and find staging-us in Oregon.',
      'Select a cluster to inspect its managed Helm charts.',
      'Open storefront on dev-south to see a simulated difference between Git and the live replica count.',
    ],
    page: 'clusters',
    cta: 'Find a cluster',
  },
  {
    id: 'labels',
    name: 'Deploy by label',
    icon: Tags,
    heading: 'One revision for a group of clusters',
    body: 'Gantry groups clusters by their labels. Choose one application and a Git revision, then review every destination before deploying.',
    steps: [
      'In Clusters, enter environment=dev and press Enter. Add team=shipping to narrow the three dev clusters to two.',
      'Choose Deploy beside an app. Review each current commit, the proposed revision and the excluded clusters.',
      'Confirm the deployment and compare the running revisions. Use the pencil on a cluster to change its labels without deploying anything.',
    ],
    page: 'clusters',
    cta: 'Explore groups',
  },
  {
    id: 'selectors',
    name: 'Selector YAML',
    icon: ScanSearch,
    heading: 'Which clusters will get this app?',
    body: 'A label filter and its YAML select the same destinations. In the Shipping example, two workers share the lab project but load different environment files.',
    steps: [
      'Expand dev-1 to trace its values files. Open Excluded to see why dev-2 falls outside the selector.',
      'Try All lab. The edge cluster now matches, but it lacks a service file. Edit the YAML or choose Tracking · lab to select only the workers.',
      'Use Import Argo CD to try the full nonprod cluster rules. The importer reads the label requirements locally and leaves the Git generator and templates alone.',
    ],
    page: 'targets',
    cta: 'Try the Shipping example',
  },
  {
    id: 'upgrades',
    name: 'Upgrade previews',
    icon: GitCompareArrows,
    heading: 'Catch a breaking change',
    body: 'This scenario models an upgrade from 3.4.8 to 4.0.0. The candidate drops two required environment bindings on checkout-api. These are fictional controller builds and example manifests.',
    steps: [
      'Select staging-us and 4.0.0. Check the removed SERVER_PORT and SESSION_STORE entries.',
      'Pin both values for this cluster. Review the remaining billing-worker label change.',
      'Upgrade just staging-us. You can also simulate a failed readiness check in the confirmation dialog to test automatic rollback.',
    ],
    page: 'upgrade',
    cta: 'Open the preview',
  },
  {
    id: 'push',
    name: 'Push delivery',
    icon: Cable,
    heading: 'Follow an event from Git',
    body: 'The proposed event bus sends a repository change to the controller responsible for the matching branch and path. The demo generates a unique revision for every new push.',
    steps: [
      'Send a test push to dev-au. This cluster starts paused.',
      'Resume delivery. Queued revisions apply in sequence, with no scheduled repository scan.',
      'Replay a delivered event. The audit log records a duplicate and the cluster stays on the latest revision.',
    ],
    page: 'deliveries',
    cta: 'Open deliveries',
  },
  {
    id: 'access',
    name: 'Identity and access',
    icon: KeyRound,
    heading: 'Try another team’s permissions',
    body: 'The demo models OIDC and SAML sign-in without sending credentials anywhere. All sample identities can inspect the fleet. Admins can change team permissions and test shared services.',
    steps: [
      'Choose the Release engineering team. Set its scope to Staging and choose permitted actions.',
      'Switch identities to Riley Chen. Compare the actions available in staging and production.',
      'Use the account menu to return to the Platform administrator.',
    ],
    page: 'access',
    cta: 'Review access',
  },
  {
    id: 'ha',
    name: 'High availability',
    icon: Network,
    heading: 'Keep delivery available',
    body: 'The design separates the dashboard, durable bus and cluster controllers. Each replica group can lose one member in this simulation.',
    steps: [
      'Stop the active replica of the bus. Inspect which member takes over.',
      'Send a push with one member down, then verify the acknowledgement.',
      'Restore the replica and review the failover in the audit log.',
    ],
    page: 'reliability',
    cta: 'Simulate a failure',
  },
] as const

function Guide() {
  const { route, go } = useDemo()
  const topic = topics.find((t) => t.id === route.id) ?? topics[0]
  return (
    <main className="site-width field-guide">
      <nav aria-label="Guide topics">
        <h2>Demo guide</h2>
        {topics.map((t) => (
          <button
            key={t.id}
            aria-current={topic.id === t.id ? 'page' : undefined}
            onClick={() => go('guide', t.id)}
          >
            <t.icon />
            {t.name}
          </button>
        ))}
      </nav>
      <article>
        <h1>{topic.heading}</h1>
        <p>{topic.body}</p>
        <ol>
          {topic.steps.map((step) => (
            <li key={step}>{step}</li>
          ))}
        </ol>
        <button
          className="btn primary"
          onClick={() => {
            if (topic.id === 'selectors') go('targets', 'tracking', undefined, undefined, shippingView)
            else if (topic.id === 'labels') go('clusters', undefined, undefined, undefined, initialView)
            else
              go(topic.page, topic.id === 'push' ? 'dev-au' : topic.id === 'upgrades' ? defaultId : undefined)
          }}
        >
          {topic.cta}
          <ArrowRight />
        </button>
        <small>
          All charts and clusters are local examples. Use the demo button to reset the active fleet.
        </small>
      </article>
    </main>
  )
}

export function Website() {
  const {
    route: { brand, page },
    go,
    open,
  } = useDemo()
  const hero = { yard: Harbor, beacon: BeaconHero, relay: Conveyor, draft: Blueprint }[brand]
  const Hero = hero
  return (
    <>
      {page === 'guide' ? (
        <>
          <SiteHeader />
          <Guide />
        </>
      ) : (
        <main>
          <div
            className="masthead"
            style={
              brand === 'beacon'
                ? {
                    backgroundImage: `linear-gradient(180deg, #012039cc, #0120390a 75%, transparent), url(${beacon})`,
                  }
                : undefined
            }
          >
            <SiteHeader />
            <Hero />
          </div>
          <Platform />
          <Enterprise />
        </main>
      )}
      <footer className="site-width site-footer">
        <button onClick={() => go('home')}>
          <Wordmark brand={brand} />
        </button>
        <span>Interactive design study. All deployments are simulated.</span>
        <button className="text-link" onClick={() => open('compare')}>
          Compare designs <ChevronDown size={15} />
        </button>
      </footer>
    </>
  )
}
