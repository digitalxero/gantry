import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test, type TestContext } from 'node:test'
import { fileURLToPath } from 'node:url'

const report = fileURLToPath(new URL('../scripts/scaling-report.mjs', import.meta.url))
const receipt = new URL('../docs/benchmarks/scaling-2026-12-25.json', import.meta.url)

function generate(t: TestContext, data: unknown) {
  const cwd = mkdtempSync(join(tmpdir(), 'gantry-scaling-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  writeFileSync(join(cwd, 'input.json'), JSON.stringify(data))
  const result = spawnSync(process.execPath, [report, 'input.json'], { cwd, encoding: 'utf8' })
  const output = join(cwd, 'dist', 'scaling-report.html')
  return { result, output }
}

test('the archived KEDA run reproduces the observed serving times and healthy request totals', (t) => {
  const { result, output } = generate(t, JSON.parse(readFileSync(receipt, 'utf8')))
  assert.equal(result.status, 0, result.stderr)
  const html = readFileSync(output, 'utf8')
  assert.match(html, /19\.5 s/)
  assert.match(html, /20\.0 s/)
  assert.match(html, /14,033 successful requests/)
})

test('a final healthy snapshot cannot conceal premature retirement in the Deployment watch', (t) => {
  const data = JSON.parse(readFileSync(receipt, 'utf8'))
  const rollback = data.releases.find(
    (r: { app: string; phase: string }) => r.app === 'dispatch' && r.phase === 'rolled_back',
  )
  assert.ok(rollback)
  for (const event of data.deployments) {
    if (
      event.name === 'dispatch-green' &&
      event.atMs >= rollback.firstClaim &&
      event.atMs <= rollback.finished
    ) {
      event.available = Math.min(7, event.available)
    }
  }
  const { result, output } = generate(t, data)
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /Missing restored capacity before retirement/)
  assert.equal(existsSync(output), false)
})
