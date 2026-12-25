import { Fragment, useId, useRef, useState, type ReactNode } from 'react'
import { ArrowRight, ChevronDown, ChevronRight, Funnel, Layers, Search, Tag, X } from 'lucide-react'
import {
  addLabels,
  formatLabel,
  groupItems,
  keysFor,
  matching,
  parseLabels,
  requirements,
  valueFor,
  type Label,
} from '../labels.ts'
import type { Cluster } from '../model.ts'
import { useDemo } from '../ui.tsx'

export function LabelText({ label }: { label: Label }) {
  return (
    <code className="label-text">
      <span>{label.key}</span>
      <i>=</i>
      <b>{label.value}</b>
    </code>
  )
}

type Suggestion = { key: string; value?: string; hint: string }
function suggestions(clusters: Cluster[], filters: Label[], text: string) {
  const [key, query] = text.trim().split(/\s*=\s*/)
  const options: Suggestion[] = []
  const keys = keysFor(clusters)
  if (query === undefined) {
    for (const k of keys) {
      const values = [...new Set(clusters.map((c) => valueFor(c, k)).filter(Boolean))]
      if (k.toLowerCase().includes(key.toLowerCase())) {
        options.push({ key: k, hint: values.slice(0, 3).join(', ') + (values.length > 3 ? '…' : '') })
      }
    }
    // Typing a value such as "dev" or "shipping" works without knowing its key.
    if (key) {
      for (const k of keys) {
        const values = [...new Set(clusters.map((c) => valueFor(c, k)))]
        for (const value of values) {
          if (
            value?.toLowerCase().includes(key.toLowerCase()) &&
            !filters.some((l) => l.key === k && l.value === value)
          )
            options.push({ key: k, value, hint: '' })
        }
      }
    }
  } else {
    const exact = parseLabels(text)
    if (exact && exact.length > 1) return []
    const scope = matching(
      clusters,
      filters.filter((f) => f.key !== key),
    )
    const values = [...new Set(clusters.map((c) => valueFor(c, key)))]
    for (const value of values) {
      if (
        !value ||
        !value.toLowerCase().includes(query.toLowerCase()) ||
        filters.some((f) => f.key === key && f.value === value)
      )
        continue
      const n = scope.filter((c) => valueFor(c, key) === value).length
      const option = { key, value, hint: n + ' cluster' + (n === 1 ? '' : 's') }
      if (value === query) options.unshift(option)
      else options.push(option)
    }
  }
  return options
}

type FieldProps = {
  filters: Label[]
  change: (filters: Label[]) => void
  draft: string
  setDraft: (value: string) => void
  label: string
  placeholder?: string
  labelsOnly?: boolean
}

export function FilterField({
  filters,
  change,
  draft,
  setDraft,
  label,
  placeholder,
  labelsOnly = false,
}: FieldProps) {
  const { fleet } = useDemo()
  const [open, setOpen] = useState(false)
  const [expanded, setExpanded] = useState<string>()
  const rules = requirements(filters)
  const expandedValues = expanded ? rules.get(expanded) : undefined
  const [index, highlight] = useState(-1)
  const ref = useRef<HTMLInputElement>(null)
  const listId = useId()
  const options = suggestions(fleet.clusters, filters, draft)
  const pending = parseLabels(draft)
  const duplicate = pending && addLabels(filters, pending).length === filters.length
  const active = open && options[index] ? index : -1
  const show = open && (labelsOnly || !draft || draft.includes('=') || options.length > 0)
  function edit(value: string) {
    setExpanded(undefined)
    setDraft(value)
    setOpen(true)
    highlight(-1)
  }
  function apply(labels: Label[]) {
    change(addLabels(filters, labels))
    setDraft('')
    ref.current?.focus()
    setOpen(false)
    highlight(-1)
  }
  function choose(option: Suggestion) {
    ref.current?.focus()
    if (option.value) apply([{ key: option.key, value: option.value }])
    else edit(option.key + '=')
  }
  function remove(i: number) {
    change(filters.filter((_, n) => n !== i))
    ref.current?.focus()
    setOpen(false)
  }
  function closeGroup() {
    ref.current?.focus()
    setOpen(false)
    setExpanded(undefined)
  }
  function step(next: number) {
    highlight(next)
    document.getElementById(listId + '-' + next)?.scrollIntoView({ block: 'nearest' })
  }
  return (
    <div
      className="filter-field"
      onKeyDown={(e) => {
        if (expanded && e.key === 'Escape') {
          e.preventDefault()
          e.stopPropagation()
          closeGroup()
        }
      }}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget)) {
          setExpanded(undefined)
          setOpen(false)
          highlight(-1)
          if (pending) {
            change(addLabels(filters, pending))
            setDraft('')
          }
        }
      }}
    >
      <div
        className="chip-box"
        onClick={(e) => {
          if (!(e.target as Element).closest('button')) {
            ref.current?.focus()
            setOpen(true)
          }
        }}
      >
        <Search size={17} aria-hidden="true" />
        <div className="chip-line">
          {filters.map((f, i) => {
            const values = rules.get(f.key)!
            if (values.size >= 3) {
              if (i > 0 && filters[i - 1].key === f.key) return null
              return (
                <span className="filter-chip multi-chip" key={f.key}>
                  <button
                    type="button"
                    aria-expanded={expanded === f.key}
                    onClick={() => {
                      setOpen(false)
                      setExpanded(f.key === expanded ? undefined : f.key)
                    }}
                  >
                    <code className="label-text">
                      <span>{f.key}</span> <i>in</i> <b>{values.size} values</b>
                    </code>
                    <ChevronDown size={14} />
                  </button>
                  <button
                    aria-label={'Remove all ' + f.key + ' values'}
                    title={'Remove all ' + f.key + ' values'}
                    type="button"
                    onClick={() => {
                      change(filters.filter((l) => l.key !== f.key))
                      closeGroup()
                    }}
                  >
                    <X size={15} />
                  </button>
                </span>
              )
            }
            return (
              <Fragment key={formatLabel(f)}>
                {i > 0 && filters[i - 1].key === f.key && <small className="chip-or">or</small>}
                <button
                  type="button"
                  className="filter-chip"
                  aria-label={'Remove ' + formatLabel(f)}
                  title={'Remove ' + formatLabel(f)}
                  onClick={() => remove(i)}
                >
                  <LabelText label={f} />
                  <X size={15} />
                </button>
              </Fragment>
            )
          })}
          <input
            ref={ref}
            type="text"
            role="combobox"
            aria-label={label}
            autoComplete="off"
            spellCheck="false"
            aria-autocomplete="list"
            aria-expanded={show}
            aria-controls={show ? listId : undefined}
            aria-activedescendant={show && active >= 0 ? listId + '-' + active : undefined}
            placeholder={filters.length ? 'Add filter…' : placeholder || 'Add filter…'}
            value={draft}
            onFocus={() => {
              setExpanded(undefined)
              setOpen(true)
            }}
            onChange={(e) => edit(e.target.value)}
            onPaste={(e) => {
              if (draft) return
              const labels = parseLabels(e.clipboardData.getData('text'))
              if (labels) {
                e.preventDefault()
                apply(labels)
              }
            }}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing) return
              if (e.key === 'Tab') {
                setOpen(false)
                highlight(-1)
              } else if (e.key === 'Escape' && (show || draft)) {
                e.preventDefault()
                e.stopPropagation()
                setOpen(false)
                highlight(-1)
                setDraft('')
              } else if (e.key === 'Backspace' && !draft && filters.length) {
                e.preventDefault()
                remove(filters.length - 1)
              } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                e.preventDefault()
                setOpen(true)
                if (options.length)
                  step(
                    e.key === 'ArrowDown'
                      ? (active + 1) % options.length
                      : active <= 0
                        ? options.length - 1
                        : active - 1,
                  )
              } else if (e.key === 'Enter' || (e.key === ',' && pending)) {
                e.preventDefault()
                if (active >= 0) choose(options[active])
                else if (pending) apply(pending)
                else if (show && options.length && (draft || labelsOnly)) choose(options[0])
                else setOpen(!open)
              }
            }}
          />
        </div>
        {(filters.length > 0 || draft) && (
          <button
            type="button"
            className="clear-chips"
            aria-label="Clear all filters"
            title="Clear all filters"
            onClick={() => {
              change([])
              setExpanded(undefined)
              setDraft('')
              setOpen(false)
            }}
          >
            <X size={17} />
          </button>
        )}
      </div>
      {expanded && expandedValues && expandedValues.size >= 3 && (
        <div className="filter-popover selected-values">
          <div className="list-caption">
            <strong>{expanded}</strong>
            <button type="button" aria-label="Close selected values" onClick={closeGroup}>
              <X size={16} />
            </button>
          </div>
          <div className="selected-list">
            {filters
              .filter((l) => l.key === expanded)
              .map((f) => (
                <button
                  key={f.value}
                  type="button"
                  className="filter-chip"
                  aria-label={'Remove ' + formatLabel(f)}
                  onMouseDown={(e) => e.preventDefault()}
                  onClick={() => {
                    change(filters.filter((l) => l !== f))
                    if (expandedValues.size === 3) closeGroup()
                  }}
                >
                  <code>{f.value}</code>
                  <X size={14} />
                </button>
              ))}
          </div>
          <button
            className="text-link"
            type="button"
            onClick={() => {
              ref.current?.focus()
              edit(expanded + '=')
            }}
          >
            Add another value
          </button>
        </div>
      )}
      {show && (
        <div className="filter-popover">
          <div className="list-caption">
            {draft.includes('=') ? 'Label values' : 'Cluster labels'}
            <small>
              {filters.length ? 'Match each key · Any value per key' : 'Choose a key or type key=value'}
            </small>
          </div>
          <div id={listId} role="listbox" aria-label="Label suggestions" className="suggestions">
            {options.map((opt, i) => (
              <button
                key={i}
                id={listId + '-' + i}
                role="option"
                aria-selected={active === i}
                type="button"
                tabIndex={-1}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => choose(opt)}
              >
                <Tag size={15} />
                {opt.value ? (
                  <LabelText label={{ key: opt.key, value: opt.value }} />
                ) : (
                  <code>{opt.key}</code>
                )}
                <small>{opt.hint}</small>
                {!opt.value && <ChevronRight size={15} />}
              </button>
            ))}
            {!options.length && (
              <div className="suggestion-empty" role="option" aria-disabled="true" aria-selected="false">
                {duplicate
                  ? 'Filter already selected.'
                  : pending
                    ? 'Press Enter to apply these filters.'
                    : 'No matching labels. Try another key or value.'}
              </div>
            )}
          </div>
          <div className="filter-help">
            {labelsOnly
              ? 'Choose a label to target its clusters.'
              : 'Type text to search, or press Enter to add a filter.'}
          </div>
        </div>
      )}
    </div>
  )
}

export function useFleetFilters(seed = '') {
  const {
    fleet,
    route: { view },
    setView,
  } = useDemo()
  const [draft, setDraft] = useState(seed)
  const change = (filters: Label[]) => setView({ ...view, filters })
  const reset = () => {
    change([])
    setDraft('')
  }
  const composing = draft.includes('=')
  const pending = parseLabels(draft)
  const search = composing ? '' : draft.trim().toLowerCase()
  // Also preview a fully typed expression before Enter. An incomplete label
  // must never turn a filtered list into an unfiltered deployment target.
  const effective = pending ? addLabels(view.filters, pending) : view.filters
  const clusters = composing && !pending ? [] : matching(fleet.clusters, effective)
  return { clusters, search, reset, effective, field: { filters: view.filters, change, draft, setDraft } }
}

export function GroupBy() {
  const {
    fleet,
    route: { view },
    setView,
  } = useDemo()
  const keys = keysFor(fleet.clusters)
  if (view.groupBy && !keys.includes(view.groupBy)) keys.push(view.groupBy)
  return (
    <label className="group-by">
      <Layers size={15} />
      Group by
      <select
        aria-label="Group by label"
        value={view.groupBy}
        onChange={(e) => setView({ ...view, groupBy: e.target.value })}
      >
        <option value="">None</option>
        {keys.map((key) => (
          <option key={key} value={key}>
            {key}
          </option>
        ))}
      </select>
    </label>
  )
}

export function GroupedRows<T>({
  items,
  cluster,
  render,
  noun,
  action,
}: {
  items: T[]
  cluster: (item: T) => Cluster
  render: (items: T[]) => ReactNode
  noun: string
  action?: (filters: Label[], rows: T[]) => ReactNode
}) {
  const {
    route: { view },
    setView,
  } = useDemo()
  const { groupBy: key, filters } = view
  if (!key) return <>{render(items)}</>
  return (
    <>
      {groupItems(items, key, cluster).map(([value, rows]) => {
        const label = { key, value }
        const narrowed = addLabels(
          filters.filter((f) => f.key !== key),
          [label],
        )
        const isolated =
          filters.filter((f) => f.key === key).length === 1 &&
          filters.some((f) => f.key === key && f.value === value)
        const name = value ? formatLabel(label) : 'No ' + key + ' label'
        return (
          <div className="label-group" key={name}>
            <details open>
              <summary>
                <ChevronDown size={16} />
                {value ? <LabelText label={label} /> : <strong>{name}</strong>}
                <small>
                  {rows.length} {noun}
                  {rows.length !== 1 ? 's' : ''}
                </small>
              </summary>
              {render(rows)}
            </details>
            {value && !isolated && (
              <div className="group-actions">
                <button
                  className="group-filter"
                  aria-label={'Filter to ' + name}
                  title={'Filter to ' + name}
                  onClick={() => setView({ ...view, filters: narrowed })}
                >
                  <Funnel size={14} />
                  <span>Filter</span>
                </button>
                {action?.(narrowed, rows)}
              </div>
            )}
          </div>
        )
      })}
    </>
  )
}

export function ViewSwitch({
  page,
  children,
  filters,
  disabled,
}: {
  page: 'clusters' | 'apps'
  children: ReactNode
  filters: Label[]
  disabled: boolean
}) {
  const { go, route } = useDemo()
  return (
    <button
      className="text-link"
      disabled={disabled}
      onClick={() => go(page, undefined, undefined, undefined, { ...route.view, filters })}
    >
      {children} <ArrowRight size={14} />
    </button>
  )
}
