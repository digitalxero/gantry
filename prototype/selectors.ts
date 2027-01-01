import { Document, parseDocument, visit } from 'yaml'
import { requirements, validKey, validLabel, type Label } from './labels.ts'

type Mapping = Record<string, unknown>
export type SelectorResult = { filters: Label[]; error?: never } | { filters?: never; error: string }

function mapping(x: unknown, name: string) {
  if (!x || typeof x !== 'object' || Array.isArray(x)) throw Error(name + ' must be a mapping.')
  return x as Mapping
}

function allow(obj: Mapping, keys: string[], where: string) {
  const extra = Object.keys(obj).find((k) => !keys.includes(k))
  if (extra !== undefined) throw Error(`Unsupported field “${extra}” in ${where}. No selector was applied.`)
}

function read(text: string) {
  if (text.length > 65536) throw Error('Paste only the selector or a file under 64 KiB.')
  const doc = parseDocument(text, { stringKeys: true, resolveKnownTags: false, prettyErrors: false })
  const issue = doc.errors[0] ?? doc.warnings[0]
  if (issue) {
    const line = text.slice(0, issue.pos[0]).split('\n').length
    throw Error(`Line ${line} · ${issue.message}`)
  }
  // The hub refuses anchors, so a file that uses one must not pass here.
  visit(doc, {
    Node(_, node) {
      if (node.anchor) throw Error('Anchors are not supported. Write each value out.')
    },
  })
  return mapping(doc.toJS({ maxAliasCount: 0 }), 'YAML')
}

// Other YAML readers see numbers, dates and booleans in plain words such as
// 1_000, 2024-01-01 or on. Quote all but ordinary names so the text means
// the same everywhere it is pasted.
const plain = /^[A-Za-z][A-Za-z0-9._/-]*$/
const reserved = /^(y|n|yes|no|on|off|true|false|null|nan|inf)$/i

function labels(key: unknown, values: unknown[]) {
  if (typeof key !== 'string' || !validKey(key)) throw Error('Enter a valid cluster label key.')
  if (!values.length) throw Error(`Choose at least one value for ${key}.`)
  return new Set(
    values.map((value) => {
      if (typeof value !== 'string' || !validLabel({ key, value })) {
        throw Error(`Use a nonempty label for ${key}. Quote numbers and booleans.`)
      }
      return value
    }),
  )
}

function decode(text: string, extract: (data: Mapping) => Map<string, Set<string>>): SelectorResult {
  try {
    const rules = extract(read(text))
    if (!rules.size) throw Error('Choose at least one target label.')
    const filters = [...rules].flatMap(([key, values]) => [...values].map((value) => ({ key, value })))
    return { filters }
  } catch (e) {
    return { error: e instanceof Error ? e.message : 'Invalid selector.' }
  }
}

// One representation for the form, the deployment manifest fragment and the URL.
export function selectorYAML(filters: Label[]) {
  const entries = [...requirements(filters)].map(([key, set]) => {
    const values = [...set]
    return [key, values.length === 1 ? values[0] : values]
  })
  const selector = Object.fromEntries(entries)
  const doc = new Document({ selector })
  visit(doc, {
    Seq(_, node) {
      node.flow = true
    },
    Scalar(_, node) {
      const text = String(node.value)
      if (!plain.test(text) || reserved.test(text)) node.type = 'QUOTE_DOUBLE'
    },
  })
  return doc.toString({ lineWidth: 0, flowCollectionPadding: false })
}

export function parseSelector(text: string) {
  return decode(text, (data) => {
    allow(data, ['selector'], 'Gantry YAML')
    const rules = new Map<string, Set<string>>()
    for (const [key, value] of Object.entries(mapping(data.selector, 'selector'))) {
      rules.set(key, labels(key, Array.isArray(value) ? value : [value]))
    }
    return rules
  })
}

// Import cluster constraints only. Never evaluate a Go template, run a generator,
// or quietly drop an unrecognized operator or a second cluster selection.
function extractArgo(data: Mapping) {
  if (data.kind === 'ApplicationSet') {
    const spec = mapping(data.spec, 'spec')
    const generators = spec.generators
    if (!Array.isArray(generators) || generators.length !== 1)
      throw Error('Use one cluster generator or one cluster and Git matrix.')
    const generator = mapping(generators[0], 'generator')
    allow(generator, ['matrix', 'clusters', 'template'], 'generator')
    if (Object.hasOwn(generator, 'matrix')) {
      if (Object.hasOwn(generator, 'clusters')) throw Error('Choose exactly one cluster generator.')
      const matrix = mapping(generator.matrix, 'matrix')
      allow(matrix, ['generators', 'template'], 'matrix')
      if (!Array.isArray(matrix.generators) || matrix.generators.length !== 2)
        throw Error('Use a matrix with one cluster generator and one Git generator.')
      const pair = matrix.generators.map((value) => mapping(value, 'matrix generator'))
      const cluster = pair.find((g) => Object.hasOwn(g, 'clusters'))
      const git = pair.find((g) => Object.hasOwn(g, 'git'))
      if (!cluster || !git || cluster === git)
        throw Error('Expected a cluster generator and a Git generator.')
      allow(cluster, ['clusters', 'template'], 'cluster generator')
      allow(git, ['git', 'template'], 'Git generator')
      data = cluster
    } else data = generator
  }
  if (Object.hasOwn(data, 'clusters')) {
    allow(data, ['clusters', 'template'], 'cluster generator')
    data = mapping(data.clusters, 'clusters')
    allow(data, ['selector', 'values', 'template'], 'clusters')
    data = mapping(data.selector, 'clusters.selector')
  } else if (Object.hasOwn(data, 'selector')) {
    allow(data, ['selector'], 'selector wrapper')
    data = mapping(data.selector, 'selector')
  }
  allow(data, ['matchLabels', 'matchExpressions'], 'cluster selector')
  const rules = new Map<string, Set<string>>()
  if ('matchLabels' in data) {
    for (const [key, value] of Object.entries(mapping(data.matchLabels, 'matchLabels'))) {
      rules.set(key, labels(key, [value]))
    }
  }
  if ('matchExpressions' in data) {
    if (!Array.isArray(data.matchExpressions)) throw Error('matchExpressions must be a list.')
    for (const raw of data.matchExpressions) {
      const rule = mapping(raw, 'expression')
      allow(rule, ['key', 'operator', 'values'], 'matchExpressions')
      if (rule.operator !== 'In' || !Array.isArray(rule.values))
        throw Error('Only In expressions with a list of values can be imported.')
      const values = labels(rule.key, rule.values)
      const key = rule.key as string
      // Two In requirements on the same key must BOTH hold in an ApplicationSet.
      const previous = rules.get(key)
      if (previous) for (const value of values) if (!previous.has(value)) values.delete(value)
      if (!values.size) throw Error(`Conflicting requirements for ${key} match no clusters.`)
      rules.set(key, values)
    }
  }
  return rules
}

export function importClusterSelector(text: string) {
  return decode(text, extractArgo)
}
