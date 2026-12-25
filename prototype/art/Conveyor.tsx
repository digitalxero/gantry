import { useEffect, useState } from 'react'
import { ArrowRight, Check, GitBranch, Send } from 'lucide-react'
import { useDemo } from '../ui.tsx'
import { can, findCluster } from '../model.ts'

export function Parcel({
  color = '#ffbf44',
  cheek = '#ed7472',
  mood = 'smile',
}: {
  color?: string
  cheek?: string
  mood?: 'smile' | 'wink' | 'surprise'
}) {
  return (
    <g fill={color} stroke="#281b4d" strokeWidth="4" strokeLinejoin="round" strokeLinecap="round">
      <path d="m3 15 26-13h89l-21 13Z" fill="white" />
      <path d="M3 15h96v78H3z" />
      <path d="m99 15 21-13v76L99 93z" />
      <path d="m99 15 21-13v76L99 93z" fill="#281b4d" fillOpacity=".19" />
      <path d="M36 15 61 2h24L61 15v18l-5-3-6 3-5-3-9 3Z" fill="#fffdf9" strokeWidth="3" />
      <g fill="#281b4d" stroke="none">
        <rect x="31" y="49" width="7.5" height="15" rx="4" />
        {mood === 'wink' ? (
          <path d="m62 59 7-6 7 6" stroke="#281b4d" fill="none" />
        ) : (
          <rect x="64" y="49" width="7.5" height="15" rx="4" />
        )}
        <ellipse cx="24" cy="66" fill={cheek} rx="6" ry="3" />
        <ellipse cx="80" cy="66" fill={cheek} rx="6" ry="3" />
      </g>
      {mood === 'surprise' ? (
        <circle cx="52" cy="67" r="5" fill="#281b4d" />
      ) : (
        <path d="M44 66q7 10 15 0" fill="none" strokeWidth="3.5" />
      )}
      <path d="M107 61v14m6-18v14" strokeWidth="2.5" />
    </g>
  )
}

function ConveyorArt({ sending, sent }: { sending: boolean; sent: boolean }) {
  return (
    <svg
      viewBox="0 0 1440 345"
      aria-hidden="true"
      className={`conveyor ${sending ? 'sending' : ''} ${sent ? 'sent' : ''}`}
    >
      <g fill="#fbf9ff" stroke="#281b4d" strokeWidth="3.5" strokeLinecap="round" strokeLinejoin="round">
        <path
          fill="#c6bbff"
          d="M-10 212H93v-26h61v-41h28v41h90v-79h55v103h127v34h680V148h82v53h21v-85h56v72h81v-46h77v182H-10Z"
          opacity=".7"
          stroke="none"
        />
        <path
          d="M-15 155h68c8-24 49-32 65-8 9-48 88-68 104 2 22-24 70-18 76 15m1152-86h-71c-8-19-39-20-51-2-15-55-98-47-101 8-17-11-44-8-53 3"
          stroke="#b3a1ef"
          fill="none"
        />
        <path d="M-60 340v-96h1560v111" fill="#281b4d" />
        <path d="M-60 287H1500v68H-60Z" fill="#7b50ed" />
        {Array.from({ length: 18 }, (_, i) => (
          <g key={i} transform={`translate(${i * 85 - 13} 300)`}>
            <path d="M0 45V0h36v45" fill="#ae96f7" />
            <path d="M10 8h16" />
          </g>
        ))}
        <g fill="#7c4ff3">
          <path d="M320 249V65a17 17 0 0 1 17-17h98a16 16 0 0 1 17 17v184h-25V76h-80v173z" />
          <path d="M452 248V66l24-11v193Z" fill="#5531b3" />
          <path d="m324 55 20-12q7-5 18-5h96q16 2 18 17l-24 11q-2-16-18-18h-90Z" fill="#bba7ff" />
          <rect x="355" y="24" width="57" height="66" rx="10" fill="#9be7c9" />
          <path d="m369 56 11 12 19-23" strokeWidth="6" fill="none" />
          <path d="M330 107h8m-8 18h8m-8 18h8m98-36h7m-7 18h7m-7 18h7" />
          <path d="M348 108h76v99h-76z" fill="#8dded3" fillOpacity=".4" stroke="none" />
        </g>
        <path d="M-20 213h1474v52H-20Z" />
        <path d="M-20 213H1450l31-16H0Z" fill="#bca9fb" />
        <path d="M-20 260h1480v14H-20Z" fill="#a996f3" />
        {Array.from({ length: 29 }, (_, i) => (
          <g key={i} transform={`translate(${i * 52 - 4} 236)`}>
            <circle r="15" fill="#ddd5fa" />
            <circle r="4.5" fill="#281b4d" />
          </g>
        ))}
        <g transform="translate(85 119)">
          <Parcel color="#f7a5cd" mood="surprise" />
        </g>
        <g transform="translate(487 162)">
          <path d="M0 0h35l-9-9m9 9-9 9m29-9h35l-9-9m9 9-9 9" fill="none" />
        </g>
        <g className="parcel-run">
          <g transform="translate(654 119)">
            <Parcel />
          </g>
          <path d="M631 168h-42m36 14h-17m25-28h-27" fill="none" />
        </g>
        <path d="M839 155h35l-9-9m9 9-9 9m29-9h35l-9-9m9 9-9 9" fill="none" />
        <g transform="translate(979 119)">
          <Parcel color="#a18bff" cheek="#f39ac4" mood="wink" />
        </g>
        <g transform="translate(1120 119)">
          <Parcel color="#9be7c9" />
        </g>
        <g transform="translate(1054 37) rotate(-5 60 46)">
          <Parcel color="#fffdf9" mood="surprise" />
        </g>
        <path d="M992 85q-20-11-13-29m17 11q-7-20 11-29m230 78 18-17m-13 31 29-6" fill="none" />
        <g transform="translate(1354 120)">
          <Parcel color="#ffbe4a" />
        </g>
        {[
          [240, 64],
          [850, 87],
          [1280, 23],
          [569, 106],
          [52, 28],
        ].map(([x, y], i) => (
          <path
            key={i}
            transform={`translate(${x} ${y}) scale(${i % 2 ? 0.58 : 0.9})`}
            fill={i % 2 ? 'white' : '#ffbf44'}
            d="M0-19Q1-4 17 0 2 3 0 19-3 3-17 0-2-3 0-19Z"
          />
        ))}
      </g>
    </svg>
  )
}

export function Conveyor() {
  const { fleet, go, act, open } = useDemo()
  const [phase, setPhase] = useState<'start' | 'sending' | 'sent'>('start')
  const c = findCluster(fleet, 'dev-south')
  const sending = phase === 'sending'
  const sent = phase === 'sent'
  useEffect(() => {
    if (!sending) return
    const timer = window.setTimeout(
      () => setPhase('sent'),
      window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 0 : 1600,
    )
    return () => window.clearTimeout(timer)
  }, [sending])
  const push = () => {
    if (!can(fleet, 'push', c)) return open('login')
    if (c.paused) return go('cluster', c.id)
    if (!act({ kind: 'push', id: c.id, chart: 'checkout-api' }, true).error) setPhase('sending')
  }
  return (
    <section className="relay-hero">
      <div className="site-width">
        <h1>You push. We ship.</h1>
        <p>
          Get changes from Git to Kubernetes with a controller in every cluster and a clear view of what’s
          going where.
        </p>
        <div className="hero-actions">
          <button className="btn primary" onClick={push} disabled={sending}>
            {sent ? <Check /> : <Send />}
            {!can(fleet, 'push', c)
              ? 'Switch demo role'
              : c.paused
                ? 'View paused cluster'
                : sending
                  ? 'Delivering…'
                  : sent
                    ? 'Send another push'
                    : 'Send a test push'}
          </button>
          <button className="btn outline" onClick={() => (sent ? go('deliveries', c.id) : go('overview'))}>
            {sent ? 'See delivery' : 'Explore the board'} <ArrowRight />
          </button>
        </div>
        <div className="relay-caption" aria-live="polite">
          <GitBranch size={15} />{' '}
          {sent
            ? `${c.revisions['checkout-api']} delivered to dev-south`
            : 'checkout-api / development / dev-south'}
        </div>
      </div>
      <ConveyorArt sending={sending} sent={sent} />
    </section>
  )
}
