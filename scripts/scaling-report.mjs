// Generate a self-contained view from one complete e2e:scaling receipt.
// Never infer when a Deployment became ready from a hub phase transition.
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import assert from 'node:assert/strict'

const {
  binaries,
  releases,
  traffic,
  snapshots,
  deployments,
  levels,
  baselineRPS,
  burstRPS,
  rpsPerPod,
  hubOutage,
  upgrade,
  totals,
} = JSON.parse(await readFile(process.argv[2] ?? 'dist/scaling-results.json', 'utf8'))
assert.equal(burstRPS, 2 * baselineRPS)
assert.deepEqual([baselineRPS, burstRPS, rpsPerPod], [36, 72, 10])
for (const name of ['controller', 'fixture', 'upgrade']) assert.match(binaries[name], /^[a-f0-9]{64}$/)
assert.equal(releases.length, 7)
for (const run of releases) {
  const { checks } = run
  const failed = run.code === 'threshold_failed'
  assert(failed ? checks.failures >= 2 : checks.passes >= 2)
  const errors = checks.results.find((x) => x.name === 'http-errors')
  assert(errors && Number.isFinite(errors.value))
  assert(
    failed
      ? errors.state === 'failed' && errors.value > 0.01
      : errors.state === 'passed' && errors.value <= 0.01,
  )
}
assert(hubOutage.start < hubOutage.end)
for (const [app, demand] of [
  ['parcel', 8],
  ['dispatch', 4],
]) {
  assert(
    snapshots.some(
      (s) =>
        s.app === app &&
        s.at >= hubOutage.start &&
        s.at <= hubOutage.end &&
        s.demand === demand &&
        s.hpa === demand &&
        s.ready === demand &&
        s.green.ready === demand &&
        s.blue.size === 0,
    ),
  )
  const total = totals.find((t) => t.app === app)
  assert(total && total.failed > 0 && total.lost === 0 && total.sent >= total.failed + total.ok)
}
assert(upgrade.code === 'upgraded' && upgrade.status === 'succeeded' && upgrade.cluster === 'dev-0')
assert.deepEqual(
  traffic.map((r) => r.app),
  ['parcel', 'dispatch', 'parcel'],
)
assert(
  snapshots.every(
    (s) =>
      [s.demand, s.ready, s.reported, s.hpa].every((n) => Number.isSafeInteger(n) && n >= 0 && n <= 8) &&
      s.limited === false,
  ),
)
assert(
  deployments.every((d) =>
    ['desired', 'available'].every((key) => Number.isInteger(d[key]) && d[key] >= 0 && d[key] <= 8),
  ),
)
assert(
  traffic.every((row) => Number.isSafeInteger(row.ok) && row.ok > 0 && row.failed === 0 && row.lost === 0),
)
const [ab, bg] = ['parcel', 'dispatch'].map((app) => {
  const runs = releases.filter((x) => x.app === app)
  assert.equal(runs.length, app === 'parcel' ? 4 : 3)
  const [initial, update, followup, rejection] = runs
  assert(
    [initial, update].every((r) => r.code === 'promoted' && r.attempts === 1 && r.firstClaim < r.finished),
  )
  const [a, b, c] = levels.filter((x) => x.app === app)
  assert.deepEqual([a.rate, b.rate, c.rate], [baselineRPS, burstRPS, baselineRPS])
  const start = b.at
  const rps = (left, right) => ((right.sent - left.sent) * 1000) / (right.at - left.at)
  const achieved = [rps(a, b), rps(b, c)]
  assert(achieved.every((v, i) => Math.abs(v - [baselineRPS, burstRPS][i]) < 1))
  assert(levels.every((point) => point.lost === 0))
  assert(Number.isSafeInteger(start))
  // Resolve an actual pair from the Deployment watch, including any
  // intermediate demand the HPA issued while the rate window filled.
  const pods = {}
  const observed = deployments.find((d) => {
    if (d.name === app + '-blue') pods.blue = d
    if (d.name === app + '-green') pods.green = d
    const ready = (color, n) => pods[color]?.desired === n && pods[color].available === n
    return (
      d.atMs >= start &&
      (app === 'parcel' ? ready('blue', 6) && ready('green', 2) : ready('blue', 4) && ready('green', 8))
    )
  })
  assert(observed && observed.atMs < update.finished, 'Missing observation of both ready slots for ' + app)
  const baseline = snapshots.find(
    (s) =>
      s.app === app &&
      s.at >= update.firstClaim &&
      s.at < start &&
      s.main === (app === 'dispatch' ? 'green' : 'blue') &&
      s.preview === 'green' &&
      s.blue.ready === 4 &&
      s.green.ready > 0,
  )
  const approved = snapshots.find(
    (s) =>
      s.app === app &&
      s.at >= update.finished &&
      s.at < followup.firstClaim &&
      s.phase === 'serving' &&
      s.demand === 8 &&
      s.green.ready === 8 &&
      !s.blue.size &&
      s.main === 'green' &&
      s.preview === 'green',
  )
  const downscaled = snapshots.find(
    (s) =>
      s.app === app &&
      s.at >= c.at &&
      s.at < followup.firstClaim &&
      s.phase === 'serving' &&
      s.demand === 4 &&
      s.hpa === 4 &&
      s.ready === 4 &&
      s.green.ready === 4 &&
      s.green.size === 4 &&
      s.blue.size === 0 &&
      s.blue.ready === 0 &&
      s.main === 'green' &&
      s.preview === 'green',
  )
  const counts = (s) => ({ stable: s.blue.ready, candidate: s.green.ready, demand: s.demand })
  assert(baseline && approved && downscaled)
  return {
    update,
    followup,
    rejection,
    baseline: counts(baseline),
    approved: counts(approved),
    downscaled: counts(downscaled),
    achieved: achieved.map((v) => v.toFixed(1)).join(' → '),
    delay: (observed.atMs - start) / 1000,
  }
})
assert.equal(ab.rejection.live, null)
assert.equal(bg.followup.preview, null)
assert.equal(ab.followup.code, 'promoted')
assert(ab.followup.attempts >= 2 && traffic[2].controllerReplacement)
const successful = traffic[0].ok + traffic[1].ok
const format = (n) => n.toLocaleString('en-US')
const bar = (label, point, expected) => {
  const { stable, candidate, demand } = point
  assert.deepEqual([stable, candidate, demand], expected)
  const width = (n) => (n * 100) / 16
  return `<div class="row">
    <span>${label}</span>
    <div class="track" aria-hidden="true">
      <span class="prev" style="width:${width(stable)}%"></span><span class="next" style="width:${width(candidate)}%"></span>
      <i style="left:${width(demand)}%"></i>
    </div>
    <b aria-label="${stable} previous plus ${candidate} candidate, ${demand} requested">${stable} + ${candidate}</b>
  </div>`
}
const ready = (name, data) => `<h3>${name} <small>8 serving pods in ${data.delay.toFixed(1)} s</small></h3>`
// Check Deployment event order as well as the final state. A zero-sized
// candidate must never precede full restoration of serving capacity.
function restored(run, previous, candidate) {
  assert.equal(run.code, 'threshold_failed')
  assert.equal(run.phase, 'rolled_back')
  const events = deployments.filter((d) => d.atMs >= run.firstClaim && d.atMs <= run.finished)
  const active = events.findIndex((d) => d.name === run.app + '-' + candidate && d.desired > 0)
  const retire = events.findIndex(
    (d, i) => i > active && d.name === run.app + '-' + candidate && d.desired === 0,
  )
  assert(active >= 0 && retire > active, 'Missing candidate lifecycle for ' + run.app)
  const beforeRetirement = events.slice(active, retire)
  const last = beforeRetirement.findLast((d) => d.name === run.app + '-' + previous)
  const held = beforeRetirement.findLast((d) => d.name === run.app + '-' + candidate)
  const checked = run.live ?? run.preview
  assert(held && held.available === checked.candidate && held.desired === checked.candidate)
  assert(
    last && last.desired === 8 && last.available === 8,
    'Missing restored capacity before retirement for ' + run.app,
  )
  const end = snapshots.find(
    (s) =>
      s.app === run.app &&
      s.at >= run.finished &&
      s.phase === 'serving' &&
      s.main === previous &&
      s.preview === previous &&
      s[previous].ready === 8 &&
      s[candidate].size === 0 &&
      s[candidate].ready === 0 &&
      s.demand === 8 &&
      s.hpa === 8,
  )
  assert(end, 'Missing serving state after rollback for ' + run.app)
  return {
    overlap: { stable: last.available, candidate: held.available, demand: checked.demand },
    restored: { stable: end[previous].ready, candidate: end[candidate].ready, demand: end.demand },
  }
}
const abRecovery = restored(ab.rejection, 'blue', 'green')
const bgRecovery = restored(bg.followup, 'green', 'blue')
const html = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Gantry · KEDA rollout test</title>
<style>
:root {
 color-scheme:light dark; --ink:var(--foreground,light-dark(#0d2936,#edf7fa));
 --dim:color-mix(in srgb,var(--muted-foreground,light-dark(#405d6b,#b1cad5)) 78%,var(--ink));
 --edge:var(--border,light-dark(#ccd6df,#395565)); --track:var(--secondary,light-dark(#e7eff2,#263e48));
 --prev:var(--chart-2,light-dark(#247f77,#81e4cd)); --next:var(--chart-1,light-dark(#d88926,#ffcc7e))
}
*{box-sizing:border-box}
body{margin:0 auto;max-width:750px;color:var(--ink);font:14px/1.5 var(--font-sans,system-ui,sans-serif);font-variant-numeric:tabular-nums}
main{padding-block:10px}p,h2,h3{margin:0}h2{font-size:19px;line-height:1.27;letter-spacing:-.02em}
small,p,summary{color:var(--dim);font-size:13px}p{margin-top:5px}h3{display:flex;align-items:baseline;justify-content:space-between;flex-wrap:wrap;gap:2px 12px;font-size:15px;margin-top:14px}
small{font-weight:450}.key{display:flex;gap:6px 17px;flex-wrap:wrap;margin-top:14px;font-size:12px}
.key span{display:flex;gap:6px;align-items:center}.key i{width:11px;height:11px;border-radius:2px}
.prev{background:var(--prev)}.next{background:var(--next)}
.key i.tick{width:0;height:14px;border-left:2px solid var(--ink)}
.row{display:grid;grid-template-columns:125px 1fr 46px;gap:10px;align-items:center;min-height:28px;font-size:13px}
.track{display:flex;height:14px;position:relative;background:var(--track);border-radius:3px}
.track i{position:absolute;top:-2px;height:18px;border-left:2px solid var(--ink);box-shadow:0 0 0 1px var(--background,light-dark(white,#192733))}
.row b{text-align:right;font-weight:550}.row:hover{background:var(--track)}
footer{margin-top:12px;padding-top:10px;border-top:1px solid var(--edge)}details{margin-top:8px}summary{cursor:pointer;text-decoration:underline;text-underline-offset:3px}
@media(max-width:410px){.row{grid-template-columns:107px 1fr 36px;gap:6px;font-size:12px}.key{gap:6px 10px}}
</style></head>
<body><main>
<h2>Gantry · Rollouts under 2× traffic</h2>
<p>36 → 72 requests/s per service · One HPA per service with a target of 10 requests/s per pod</p>
<div class="key"><span><i class="prev"></i>Previous pods</span><span><i class="next"></i>Candidate pods</span><span><i class="tick"></i>HPA request</span></div>
${ready('A/B · 25% preview', ab)}
${bar('Before spike', ab.baseline, [4, 1, 4])}
${bar('Preview', ab.update.preview, [6, 2, 8])}
${bar('Live check', ab.update.live, [6, 8, 8])}
${bar('After approval', ab.approved, [0, 8, 8])}
${bar('Back at 36/s', ab.downscaled, [0, 4, 4])}
${ready('Blue/green', bg)}
${bar('Before spike', bg.baseline, [4, 4, 4])}
${bar('Live check', bg.update.live, [4, 8, 8])}
${bar('After approval', bg.approved, [0, 8, 8])}
${bar('Back at 36/s', bg.downscaled, [0, 4, 4])}
<h3>Rollback after HTTP 5xx errors</h3>
<p>Gantry waits for the previous version to handle the full load before retiring the failed candidate.</p>
${bar('A/B preview', ab.rejection.preview, [6, 2, 8])}
${bar('A/B overlap', abRecovery.overlap, [8, 2, 8])}
${bar('A/B restored', abRecovery.restored, [8, 0, 8])}
${bar('Blue/green live', bg.followup.live, [4, 8, 8])}
${bar('Blue/green overlap', bgRecovery.overlap, [8, 8, 8])}
${bar('Blue/green restored', bgRecovery.restored, [8, 0, 8])}
<footer>Healthy updates · <strong>${format(successful)} successful requests</strong> · 0 lost · 0 failed
<p>The separate controller replacement test completed ${format(traffic[2].ok)} more requests without a loss or error.</p>
<details><summary>How to read the measurements</summary>
<p>Each bar counts pods on the previous and candidate releases. The marker shows requested serving capacity. Extra pods allow for rounding, candidate warmup and rollback. These services shared a single disposable kind cluster.</p>
<p>Measured requests/s across the two intervals were ${ab.achieved} for A/B and ${bg.achieved} for blue/green.</p>
<p>Timing starts when the client acknowledges the higher rate and ends at the first Deployment event showing the required pods available. It includes the Prometheus rate window, HPA sync and pod startup.</p>
<p>Both original versions reached eight available pods before Gantry retired the failing candidates. With both hubs offline, one service scaled up as the other scaled down. A controller upgrade succeeded with both HPAs active.</p>
<p>Healthy totals exclude bootstrap and injected errors. The test used direct Service traffic and a fixed 25% A/B split. Production capacity depends on the workload and ingress.</p>
</details></footer></main></body></html>`
await mkdir('dist', { recursive: true })
await writeFile('dist/scaling-report.html', html)
console.log('Wrote dist/scaling-report.html')
