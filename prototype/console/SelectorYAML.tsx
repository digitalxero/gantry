import { useRef, useState } from 'react'
import { Check, CodeXml, Copy, FileInput, Pencil, TriangleAlert } from 'lucide-react'
import { matching, requirements, type Label } from '../labels.ts'
import { importClusterSelector, selectorYAML } from '../selectors.ts'
import { sampleAppSet } from '../shipping.ts'
import { Dialog, useDemo } from '../ui.tsx'

export function ImportSelector({
  close,
  onImport,
}: {
  close: () => void
  onImport: (filters: Label[]) => void
}) {
  const { fleet } = useDemo()
  const [text, setText] = useState('')
  const parsed = importClusterSelector(text)
  const count = parsed.filters ? matching(fleet.clusters, parsed.filters).length : 0
  return (
    <Dialog title="Import Argo CD selector" close={close} className="import-selector" wide>
      <p>
        Paste a cluster selector or an ApplicationSet with one cluster generator. A two-generator Git matrix
        is supported. Only <code>matchLabels</code> and <code>In</code> requirements are imported.
      </p>
      <div className="code-tools">
        <strong>ApplicationSet YAML</strong>
        <button className="text-link" onClick={() => setText(sampleAppSet)}>
          <FileInput size={15} />
          Use Shipping example
        </button>
      </div>
      <textarea
        aria-label="ApplicationSet YAML"
        value={text}
        onChange={(e) => setText(e.target.value)}
        placeholder={'selector:\n  matchLabels:\n    cluster_type: worker'}
        spellCheck={false}
        autoFocus
      />
      {text &&
        (parsed.filters ? (
          <div className="import-preview">
            <strong>
              {count} of {fleet.clusters.length} candidate clusters
            </strong>
            {[...requirements(parsed.filters)].map(([key, values]) => (
              <code key={key}>
                <b>{key}</b> in {[...values].join(', ')}
              </code>
            ))}
          </div>
        ) : (
          <span className="yaml-error" role="alert">
            {parsed.error}
          </span>
        ))}
      <small>
        Runs locally. Git file discovery, Go templates and sync policies are outside this import. Applying
        replaces only the current filters.
      </small>
      <div className="modal-actions">
        <button className="btn outline" onClick={close}>
          Cancel
        </button>
        <button
          className="btn primary"
          onClick={() => {
            if (parsed.filters) onImport(parsed.filters)
          }}
          disabled={!parsed.filters}
        >
          Use cluster rules
        </button>
      </div>
    </Dialog>
  )
}

export function SelectorYAML({
  filters,
  edit,
  onEdit,
  onApply,
  error,
  pending,
}: {
  filters: Label[]
  edit?: string
  onEdit: (text?: string) => void
  onApply: () => void
  error?: string
  pending: boolean
}) {
  const { tell } = useDemo()
  const pre = useRef<HTMLPreElement>(null)
  const text = selectorYAML(filters)
  const editing = edit !== undefined
  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      tell('Selector YAML copied')
    } catch {
      if (!pre.current) return
      const range = document.createRange()
      range.selectNodeContents(pre.current)
      const selection = window.getSelection()
      selection?.removeAllRanges()
      selection?.addRange(range)
      tell('Selector selected. Use your device’s Copy command.')
    }
  }
  return (
    <div className="yaml-pane">
      <div className="code-tools">
        <h2>
          <CodeXml size={18} />
          Selector YAML
        </h2>
        <div className="actions">
          {editing ? (
            <>
              <button className="text-link" onClick={() => onEdit()}>
                Cancel
              </button>
              <button className="text-link" onClick={onApply} disabled={!!error}>
                <Check size={15} />
                Apply YAML
              </button>
            </>
          ) : (
            <>
              <button className="text-link" disabled={pending} onClick={() => onEdit(text)}>
                <Pencil size={14} />
                Edit YAML
              </button>
              <button
                className="text-link"
                disabled={pending || !filters.length}
                onClick={copy}
                aria-label="Copy YAML"
              >
                <Copy size={14} />
                Copy
              </button>
            </>
          )}
        </div>
      </div>
      {editing ? (
        <>
          <textarea
            aria-label="Gantry selector YAML"
            value={edit}
            onChange={(e) => onEdit(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Escape') onEdit()
              if ((e.metaKey || e.ctrlKey) && e.key === 'Enter' && !error) onApply()
            }}
            rows={Math.min(13, Math.max(4, edit.trimEnd().split('\n').length + 1))}
            spellCheck={false}
            autoFocus
          />
          {error ? (
            <span className="yaml-error" role="alert">
              <TriangleAlert size={15} />
              {error}
            </span>
          ) : (
            <small>Previewing edits. Apply YAML to use this selector.</small>
          )}
        </>
      ) : pending ? (
        <p className="empty-selector">Finish the label to preview its YAML.</p>
      ) : (
        <pre className="selector-code" ref={pre} tabIndex={0} aria-label="Current selector YAML">
          {text
            .trimEnd()
            .split('\n')
            .map((line, i, lines) => {
              const split = line.indexOf(':')
              return (
                <span key={i}>
                  {split < 0 ? (
                    line
                  ) : (
                    <>
                      <b>{line.slice(0, split + 1)}</b>
                      {line.slice(split + 1)}
                    </>
                  )}
                  {i < lines.length - 1 ? '\n' : ''}
                </span>
              )
            })}
        </pre>
      )}
    </div>
  )
}
