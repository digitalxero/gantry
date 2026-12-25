import { useId, useState } from 'react'
import { ArrowUpRight, GitCompareArrows, ScanLine } from 'lucide-react'
import { useDemo } from '../ui.tsx'

function Drawing({ candidate }: { candidate: boolean }) {
  const id = useId()
  return (
    <svg
      className="blueprint"
      viewBox="0 0 660 550"
      role="img"
      aria-label={
        candidate
          ? 'Candidate controller removes two environment variables.'
          : 'Current controller includes both required environment variables.'
      }
    >
      <defs>
        <pattern id={id} width="7" height="7" patternUnits="userSpaceOnUse">
          <path d="M-2 2 2-2M0 7 7 0m-2 9 4-4" stroke="#8cccff" strokeWidth="1" />
        </pattern>
        <g id={id + 'unit'} fill="#163fbc" stroke="#effaff" strokeLinejoin="round" strokeWidth="1.65">
          <path d="m0 0 178-80 99 44-178 81Z" fill={`url(#${id})`} />
          <path d="M0 0v61l99 46V45Zm277-36v61l-178 82V45Z" />
          <path d="m6 9 86 39v48L6 57ZM49 29v47m-31-58v40m21-30v40m21-31v42m20-32v41" />
          <path d="m20 37 12 5m35 16 9 5M101 50l173-79m-173 129 173-80" />
          {Array.from({ length: 16 }, (_, i) => (
            <path key={i} d={`M${110 + i * 10.5} ${50 - i * 4.8}v42`} />
          ))}
          <path d="m8 0 170-76 90 40-169 77Z" fill="none" />
        </g>
      </defs>
      <g fill="none" stroke="#a2e9ff" strokeWidth="1">
        {[
          [24, 29],
          [635, 29],
          [24, 506],
          [635, 506],
        ].map(([x, y]) => (
          <path key={x + y} d={`M${x - 8} ${y}h16m-8-8v16`} />
        ))}
        <path
          strokeDasharray="5 6"
          d="M77 147v235M307 253v232M535 146v234M306 45v420M41 362 568 125M565 361 41 124"
        />
        <path d="M72 170H34m38 211H34m9-210v209m-6-204 12-12m-12 224 12-12m29 24-10 19m245 83-10 19M73 411l235 102M79 407l-12 9m247 92-12 10" />
        <path d="M77 378 306 273 536 378 306 480Z" fill={`url(#${id})`} />
        <path d="M77 369 306 264 536 369 306 471Z" fill="#163fbc" stroke="#fff" strokeWidth="2" />
        <path d="m89 369 217-100 217 100-217 97Z" />
        <path d="M78 252 306 150l230 102-230 105Z" strokeWidth="2" fill="#163fbc" />
        <path d="M78 259 306 364 536 259M78 266 306 371 536 266" />
        <path d="M78 142 306 39l230 103-230 105Z" fill="#163fbc" strokeWidth="2" stroke="#fff" />
        <path d="M78 150 306 255 536 150M78 157 306 262 536 157" />
        <path d="m116 143 192-89 190 89-190 87Z" />
        <path d="m122 143 186-83 184 83-184 83Z" fill={`url(#${id})`} />
      </g>
      <use href={`#${id}unit`} x="125" y="326" />
      <use href={`#${id}unit`} x="226" y="373" />
      <g className={candidate ? 'candidate' : ''}>
        <use href={`#${id}unit`} x="125" y="210" />
        <use href={`#${id}unit`} x="226" y="257" />
      </g>
      <use href={`#${id}unit`} x="163" y="115" />
      <g fill="#d2efff" fontFamily="IBM Plex Mono" fontSize="15">
        <text x="28" y="303" transform="rotate(-90 28 303)">
          3 layers
        </text>
        <text x="119" y="449" transform="rotate(23.6 119 449)">
          checkout-api
        </text>
        <path d="m394 99 40-45h177M450 395l32 50h130" fill="none" stroke="#d2efff" />
        <circle cx="394" cy="99" r="4" />
        <circle cx="450" cy="395" r="4" />
        <text x="447" y="46">
          Controller
        </text>
        <text x="493" y="436">
          Helm chart
        </text>
        <g fill={candidate ? '#ffde72' : '#a2e9ff'}>
          <path
            d="m448 275 47-39h145"
            stroke={candidate ? '#ffde72' : '#a2e9ff'}
            strokeWidth="2"
            fill="none"
          />
          <circle cx="448" cy="275" r="5" />
          <text x="501" y="224">
            {candidate ? '2 vars removed' : '2 vars present'}
          </text>
        </g>
      </g>
    </svg>
  )
}

export function Blueprint() {
  const [candidate, setCandidate] = useState(true)
  const { go } = useDemo()
  return (
    <div className="draft-hero site-width">
      <div>
        <h1>
          Know what
          <br />
          will change.
        </h1>
        <p>
          Review the Helm manifests each controller would produce before it touches a live cluster. Choose one
          Kubernetes cluster for the rollout.
        </p>
        <div className="hero-actions">
          <button className="btn primary" onClick={() => go('upgrade', 'staging-us')}>
            <GitCompareArrows /> Inspect the diff
          </button>
          <button className="btn outline" onClick={() => go('guide', 'upgrades')}>
            Read the guide
            <ArrowUpRight />
          </button>
        </div>
      </div>
      <div className="drawing-area">
        <Drawing candidate={candidate} />
        <div className="draw-controls">
          <ScanLine size={17} />
          <button aria-pressed={!candidate} onClick={() => setCandidate(false)}>
            Current 3.4.8
          </button>
          <button aria-pressed={candidate} onClick={() => setCandidate(true)}>
            Candidate 4.0.0
          </button>
        </div>
      </div>
    </div>
  )
}
