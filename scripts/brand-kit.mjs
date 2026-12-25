import { readFile, mkdir, writeFile } from 'node:fs/promises'
import { openSync } from 'fontkit'
import { zipSync, strToU8 } from 'fflate'
import { identities, brands } from '../prototype/brands.ts'

// Match the lockups rendered by the browser. Outlined paths stay editable in a
// vector editor and preserve the type treatment on machines without these fonts.
const settings = {
  yard: {
    face: 'manrope',
    weight: 800,
    tracking: -0.062,
    size: 1.13,
    gap: 0.31,
    ink: '#19222E',
    light: '#FA571C',
    dark: '#FA571C',
  },
  beacon: {
    face: 'newsreader',
    weight: 520,
    tracking: -0.05,
    size: 1,
    gap: 0.27,
    ink: '#071C26',
    light: '#097E6C',
    dark: '#81E4CD',
  },
  relay: {
    face: 'bricolage-grotesque',
    weight: 800,
    tracking: -0.062,
    size: 1,
    gap: 0.27,
    ink: '#281B4D',
    light: '#663BE3',
    dark: '#C0A9FF',
  },
  draft: {
    face: 'barlow-condensed',
    weight: 700,
    tracking: 0.005,
    size: 1,
    gap: 0.26,
    ink: '#14284D',
    light: '#163FBC',
    dark: '#FCFCF7',
  },
}

function draw(key, symbol, reverse) {
  const cfg = settings[key]
  const variable = key !== 'draft'
  const folder = variable ? '@fontsource-variable' : '@fontsource'
  const file = `${cfg.face}-latin-${variable ? 'wght' : cfg.weight}-normal.woff2`
  const family = openSync(`node_modules/${folder}/${cfg.face}/files/${file}`)
  const font = variable ? family.getVariation({ wght: cfg.weight }) : family
  const em = font.unitsPerEm
  const name = key === 'draft' ? 'GANTRY' : key === 'relay' ? 'gantry' : 'Gantry'
  const run = font.layout(name)
  const size = cfg.size * em
  const capCenter = font.layout('H').bbox.maxY / 2
  const base = Math.max(size / 2 + capCenter, run.bbox.maxY)
  const height = Math.ceil(Math.max(base - run.bbox.minY, base - capCenter + size / 2))
  let x = size + em * cfg.gap - run.bbox.minX
  let width = 0
  const word = run.glyphs
    .map((g, i) => {
      const p = run.positions[i]
      const dx = Math.round(x + p.xOffset)
      const dy = Math.round(base - p.yOffset)
      const svg = `  <path transform="translate(${dx} ${dy}) scale(1 -1)" d="${g.path.toSVG()}"/>`
      width = Math.max(width, Math.ceil(dx + g.bbox.maxX))
      x += p.xAdvance + em * cfg.tracking
      return svg
    })
    .join('\n')
  const logo = symbol
    .trim()
    .replace('<svg ', `<svg y="${Math.round(base - capCenter - size / 2)}" width="${size}" height="${size}" `)
    .replace(/fill="#[a-f0-9]+"/i, `fill="${reverse ? cfg.dark : cfg.light}"`)
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${width} ${height}" fill="${reverse ? '#ffffff' : cfg.ink}" role="img" aria-label="Gantry">
  ${logo}
${word}
</svg>\n`
}

export async function brandKit() {
  const files = {}
  for (const key of brands) {
    const symbol = await readFile(`assets/marks/${key}.svg`, 'utf8')
    const assets = {
      'symbol.svg': symbol,
      'on-light.svg': draw(key, symbol, false),
      'on-dark.svg': draw(key, symbol, true),
      'identity.json': JSON.stringify(identities[key], null, 2) + '\n',
    }
    await mkdir(`dist/brands/${key}`, { recursive: true })
    for (const [name, content] of Object.entries(assets)) {
      await writeFile(`dist/brands/${key}/${name}`, content)
      files[`${key}/${name}`] = strToU8(content)
    }
  }
  files['directions.md'] = await readFile('design/directions.md')
  await writeFile('dist/gantry-brand-kit.zip', zipSync(files, { mtime: new Date(2020, 0, 1) }))
}
