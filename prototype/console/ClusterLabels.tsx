import { useId, useState } from 'react'
import { Pencil, Plus, Trash2, Check, LockKeyhole } from 'lucide-react'
import {
  addLabels,
  checkLabels,
  derivedProject,
  fixedKeys,
  fixedLabels,
  formatLabel,
  keysFor,
  valueFor,
  type Label,
} from '../labels.ts'
import { can, type Cluster } from '../model.ts'
import { Dialog, useDemo } from '../ui.tsx'
import { LabelText } from './FleetFilters.tsx'

function asPairs(record: Record<string, string>) {
  return Object.entries(record).map(([key, value]) => ({ key, value }))
}
function LabelEditor({ c, close }: { c: Cluster; close: () => void }) {
  const { fleet, act } = useDemo()
  const original = asPairs(c.labels)
  const [rows, setRows] = useState<Label[]>(original)
  const id = useId()
  const error = checkLabels(rows)
  function update(i: number, part: Partial<Label>) {
    setRows(rows.map((row, index) => (index === i ? { ...row, ...part } : row)))
  }
  const changed = JSON.stringify(original) !== JSON.stringify(rows)
  return (
    <Dialog title={'Labels for ' + c.id} close={close} className="edit-labels">
      <p>
        Groups and application filters update when you save. Editing labels doesn’t deploy an app or change
        access.
      </p>
      {c.sample === 'shipping' && (
        <p className="project-rule">
          Shipping derives <code>project</code> from <code>environment</code>. Add a project label to override
          that rule.
        </p>
      )}
      <div className="edit-rows">
        {rows.map(({ key, value }, i) => {
          const values = [...new Set(fleet.clusters.map((c) => valueFor(c, key)).filter(Boolean))]
          return (
            <div className="edit-row" key={i}>
              <input
                aria-label={'Label key ' + (i + 1)}
                placeholder="Key"
                value={key}
                autoFocus={i >= original.length && i === rows.length - 1}
                list={id + '-keys'}
                autoComplete="off"
                spellCheck="false"
                onChange={(e) => update(i, { key: e.target.value })}
              />
              <span>=</span>
              <input
                aria-label={'Label value ' + (i + 1)}
                placeholder="Value"
                value={value}
                list={id + '-values-' + i}
                autoComplete="off"
                spellCheck="false"
                onChange={(e) => update(i, { value: e.target.value })}
              />
              <datalist id={id + '-values-' + i}>
                {values.map((v) => (
                  <option value={v} key={v} />
                ))}
              </datalist>
              <button
                className="icon-button"
                aria-label={'Delete label ' + (key || i + 1)}
                title="Delete label"
                onClick={() => setRows(rows.filter((_, j) => i !== j))}
              >
                <Trash2 size={16} />
              </button>
            </div>
          )
        })}
        <datalist id={id + '-keys'}>
          {keysFor(fleet.clusters)
            .filter((k) => !fixedKeys.includes(k))
            .map((k) => (
              <option value={k} key={k} />
            ))}
        </datalist>
        <button className="text-link" onClick={() => setRows([...rows, { key: '', value: '' }])}>
          <Plus /> Add label
        </button>
      </div>
      {error && (
        <span role="alert" className="label-error">
          {error}
        </span>
      )}
      <div className="identity-labels">
        <small>
          <LockKeyhole size={13} /> Managed by Gantry
        </small>
        <div className="labels-inline">
          {asPairs(fixedLabels({ ...c, labels: Object.fromEntries(rows.map((r) => [r.key, r.value])) })).map(
            (l) => (
              <LabelText key={l.key} label={l} />
            ),
          )}
        </div>
      </div>
      <div className="modal-actions">
        <button className="btn outline" onClick={close}>
          Cancel
        </button>
        <button
          className="btn primary"
          disabled={!!error || !changed}
          onClick={() => {
            if (!act({ kind: 'labels', id: c.id, labels: rows }).error) close()
          }}
        >
          <Check /> Save labels
        </button>
      </div>
    </Dialog>
  )
}

export function ClusterLabels({ c, compact = false }: { c: Cluster; compact?: boolean }) {
  const {
    fleet,
    route: { view },
    setView,
    go,
  } = useDemo()
  const [edit, setEdit] = useState(false)
  const project = derivedProject(c)
  const labels = compact
    ? asPairs({ ...c.labels, ...(project && { project }) }).filter((l) => l.key !== view.groupBy)
    : [...asPairs(c.labels), ...asPairs(fixedLabels(c))]
  const editable = can(fleet, 'labels', c)
  function select(label: Label) {
    if (compact) {
      const active = view.filters.some((f) => formatLabel(f) === formatLabel(label))
      setView({
        ...view,
        filters: active
          ? view.filters.filter((f) => formatLabel(f) !== formatLabel(label))
          : addLabels(view.filters, [label]),
      })
    } else go('clusters', undefined, undefined, undefined, { ...view, filters: [label] })
  }
  return (
    <div className={compact ? 'row-labels' : 'panel detail-labels'}>
      {!compact && <h2>Cluster labels</h2>}
      <div className="labels-inline">
        {labels.map((l) => (
          <button
            key={l.key}
            className="toggle-label"
            aria-label={'Filter by ' + formatLabel(l) + ' on ' + c.id}
            title={'Filter by ' + formatLabel(l)}
            aria-pressed={compact ? view.filters.some((f) => formatLabel(f) === formatLabel(l)) : undefined}
            onClick={() => select(l)}
          >
            <LabelText label={l} />
          </button>
        ))}
        {!labels.length && <small>No other labels</small>}
        {editable && (
          <button
            className={compact ? 'icon-button edit-icon' : 'btn outline small'}
            title={'Edit labels for ' + c.id}
            aria-label={'Edit labels for ' + c.id}
            onClick={() => setEdit(true)}
          >
            <Pencil size={14} />
            {!compact && 'Edit labels'}
          </button>
        )}
      </div>
      {edit && <LabelEditor c={c} close={() => setEdit(false)} />}
    </div>
  )
}
