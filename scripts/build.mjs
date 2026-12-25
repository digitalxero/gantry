import { build } from 'esbuild'
import { mkdir, readFile, writeFile } from 'node:fs/promises'
import { feature } from 'topojson-client'
import { brandKit } from './brand-kit.mjs'

// Trace the coastline once at build time. The UI scales this drawing and its pins together.
const world = JSON.parse(await readFile('node_modules/world-atlas/land-110m.json', 'utf8'))
const land = feature(world, world.objects.land).features[0].geometry

// The atlas places a vertex at ±180° on each crossing. Duplicate it at
// both edges so the planar SVG never draws a line across the whole ocean.
function splitAtDateLine(ring) {
  if (ring.every(([, lat]) => lat < -60)) return [] // Antarctica is outside the fleet map.
  const pieces = [[]]
  for (const [lon, lat] of ring) {
    const current = pieces.at(-1)
    const prev = current.at(-1)
    if (prev && Math.abs(prev[0] - lon) > 180) {
      const edge = 180 * Math.sign(prev[0])
      const crossing = prev[0] === edge ? prev[1] : lat
      current.push([edge, crossing])
      pieces.push([[-edge, crossing]])
    }
    pieces.at(-1).push([lon, lat])
  }
  if (pieces.length > 1) {
    const last = pieces.pop()
    pieces[0] = last.concat(pieces[0])
  }
  return pieces.filter((piece) => piece.length > 2)
}

const coastline = land.coordinates
  .flatMap((rings) =>
    rings.flatMap(splitAtDateLine).map((ring) => {
      const points = ring.map(([x, y]) => [Math.round((180 + x) * 3), Math.round((84 - y) * 3)])
      return 'M' + points.map((p) => p.join(',')).join(' ') + 'Z'
    }),
  )
  .join('')

const packages = JSON.parse(await readFile('package.json', 'utf8'))
const licenses = await Promise.all(
  [...Object.keys(packages.dependencies), 'world-atlas'].map(
    async (name) => name + '\n' + (await readFile(`node_modules/${name}/LICENSE`, 'utf8')),
  ),
)
await mkdir('dist', { recursive: true })

async function bundle(name, start = '', embedded = false) {
  const result = await build({
    entryPoints: ['prototype/main.tsx'],
    outfile: 'dist/app.js',
    bundle: true,
    write: false,
    legalComments: 'inline',
    minify: true,
    target: 'es2022',
    format: 'iife',
    loader: { '.woff2': 'dataurl', '.svg': 'dataurl', '.webp': 'dataurl' },
    define: {
      'process.env.NODE_ENV': '"production"',
      __LAND__: JSON.stringify(coastline),
      __EMBED__: JSON.stringify(embedded),
      __START__: JSON.stringify(start),
    },
  })
  const get = (ext) => result.outputFiles.find((f) => f.path.endsWith(ext)).text
  const css = embedded ? get('.css').replaceAll('100dvh', '915px') : get('.css')
  const body = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="description" content="Explore four Gantry GitOps concepts in a simulated Kubernetes fleet.">
  <title>Gantry</title>
  <link rel="icon" href="data:,">
  <style>${css}</style>
</head>
<body>
  <div id="root"${embedded ? ' class="embedded"' : ''}></div>
  <script>${get('.js').replace(/<\/script/gi, '<\\/script')}</script>
  <noscript>Enable JavaScript to try Gantry’s interactive mock fleet.</noscript>
</body>
</html>
<!-- ${licenses.join('\n\n').replaceAll('--', '–')} -->`
  const path = `dist/${name}.html`
  await writeFile(path, body)
  console.log(`${path}  ${Math.round(Buffer.byteLength(body) / 1024)} KiB`)
}
await bundle('gantry')
await bundle('console', '#/beacon/clusters')
await bundle('inline', '#/beacon/clusters?label=environment=dev', true)
const shipping =
  '#/beacon/targets/tracking?sample=shipping&label=project=lab&label=cluster_type=worker&group=project'
await bundle('shipping', shipping)
await bundle('shipping-inline', shipping, true)
await brandKit()
