import { useState } from 'react'
import { ArrowLeftRight, Box, ChevronDown, CodeXml, FileInput, ListFilter, Shuffle } from 'lucide-react'
import { addLabels, initialView, matching, parseLabels, type Label } from '../labels.ts'
import { availableCharts, chartVersions, type Chart } from '../model.ts'
import { tracking, trackingSelector, shippingView, sampleAppSet } from '../shipping.ts'
import { importClusterSelector, parseSelector } from '../selectors.ts'
import { useDemo } from '../ui.tsx'
import { DeployButton } from './Deploy.tsx'
import { FilterField } from './FleetFilters.tsx'
import { ImportSelector, SelectorYAML } from './SelectorYAML.tsx'
import { TargetResults } from './TargetResults.tsx'

const shippingPresets: [string, Label[]][] = [
  ['Tracking · lab', trackingSelector],
  ['All lab', [{ key: 'project', value: 'lab' }]],
  ['v2 worker', parseLabels('environment=lab-v2 cluster_type=worker')!],
  ['Nonprod', importClusterSelector(sampleAppSet).filters!],
]
const standardPresets: [string, Label[]][] = [
  ['All dev', parseLabels('environment=dev')!],
  ['Shipping in dev', parseLabels('environment=dev team=shipping')!],
  ['Staging', parseLabels('environment=staging')!],
]

export function SelectorLink({
  filters,
  chart,
  disabled = false,
}: {
  filters: Label[]
  chart?: Chart
  disabled?: boolean
}) {
  const { go, route } = useDemo()
  return (
    <button
      className="btn outline"
      disabled={disabled}
      onClick={() => go('targets', chart, undefined, undefined, { ...route.view, filters })}
    >
      <CodeXml size={16} />
      Selector YAML
    </button>
  )
}

function ProjectRule() {
  return (
    <details className="project-help">
      <summary>
        <Shuffle size={15} />
        <span>
          <b>Project rule</b> <code>lab-v2</code> and <code>lab</code> share <code>project=lab</code>.
        </span>
        <ChevronDown size={16} />
      </summary>
      <div>
        <p>
          In this sample, Shipping trims a trailing <code>-standard</code>, then a trailing <code>-v2</code>,
          from the environment before matching. An explicit <code>project</code> label wins. The original
          environment stays available for filtering and shared values.
        </p>
        <p>
          For example, <code>preview-standard</code> maps to <code>preview</code>. A project is optional. It
          grants no access. The <code>team=shipping</code> label belongs to the application.
        </p>
      </div>
    </details>
  )
}

export function Targets() {
  const { fleet, route, setView, go } = useDemo()
  const { view } = route
  const shipping = view.sample === 'shipping'
  const charts = availableCharts(fleet)
  const chart = charts.find((name) => name === route.id) ?? charts[0]
  const [draft, setDraft] = useState('')
  const [edit, onEdit] = useState<string>()
  const [importing, showImport] = useState(false)
  const editing = edit !== undefined
  const parsed = editing ? parseSelector(edit) : undefined
  const typed = parseLabels(draft)
  const pending = !!draft.trim() && !typed
  const filters = parsed?.filters ?? (typed ? addLabels(view.filters, typed) : view.filters)
  const preview = !!parsed || pending
  function apply(filters: Label[]) {
    setDraft('')
    onEdit(undefined)
    setView({ ...view, filters })
  }
  function swapSample() {
    if (shipping)
      go('targets', undefined, undefined, undefined, { ...initialView, filters: standardPresets[0][1] })
    else go('targets', 'tracking', undefined, undefined, shippingView)
  }
  return (
    <>
      <header className="page-title targets-title">
        <div>
          <h1>Deployment targets</h1>
          <div className="target-subtitle">
            <label className="target-app">
              <Box size={16} />
              <select
                aria-label="Application to target"
                value={chart}
                disabled={editing || pending}
                onChange={(e) => go('targets', e.target.value, undefined, undefined, { ...view, filters })}
                style={{ width: chart.length + 3.1 + 'ch' }}
              >
                {charts.map((name) => (
                  <option key={name}>{name}</option>
                ))}
              </select>
            </label>
            <small>
              {chart === 'tracking' ? tracking.chart : 'Helm chart'} · {chartVersions[chart]}
            </small>
          </div>
        </div>
        <DeployButton
          review
          chart={chart}
          filters={filters}
          disabled={preview || !filters.length || !matching(fleet.clusters, filters).length}
        />
      </header>
      <section className="panel target-builder">
        <div className="selector-form">
          <div className="code-tools">
            <h2>
              <ListFilter size={18} />
              Cluster selector
            </h2>
            <button className="text-link" disabled={editing} onClick={() => showImport(true)}>
              <FileInput size={15} />
              Import Argo CD
            </button>
          </div>
          <fieldset disabled={editing}>
            <FilterField
              label="Filter targets by label"
              filters={parsed?.filters ?? view.filters}
              change={apply}
              draft={draft}
              setDraft={setDraft}
              labelsOnly
              placeholder="Add a target label…"
            />
            <div className="selector-presets">
              {(shipping ? shippingPresets : standardPresets).map(([name, preset]) => (
                <button
                  key={name}
                  aria-pressed={
                    !pending &&
                    preset.length === filters.length &&
                    preset.every((p) => filters.some((f) => f.key === p.key && f.value === p.value))
                  }
                  onClick={() => apply(preset)}
                >
                  {name}
                </button>
              ))}
            </div>
          </fieldset>
        </div>
        <SelectorYAML
          filters={filters}
          edit={edit}
          onEdit={onEdit}
          onApply={() => {
            if (parsed?.filters) apply(parsed.filters)
          }}
          error={parsed?.error}
          pending={pending}
        />
        {shipping && <ProjectRule />}
      </section>
      <TargetResults
        chart={chart}
        filters={filters}
        pending={
          parsed?.error
            ? 'Fix the YAML to preview destinations.'
            : pending
              ? 'Finish the label to preview destinations.'
              : undefined
        }
        previewOnly={preview}
      />
      <div className="sample-bar">
        <small>Sample inventory · All paths and revisions are fictional.</small>
        <button className="text-link" disabled={editing} onClick={swapSample}>
          <ArrowLeftRight size={15} />
          {shipping ? 'Original fleet' : 'Explore Shipping example'}
        </button>
      </div>
      {importing && (
        <ImportSelector
          close={() => showImport(false)}
          onImport={(f) => {
            apply(f)
            showImport(false)
          }}
        />
      )}
    </>
  )
}
