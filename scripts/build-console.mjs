import { build } from 'esbuild'
import { readFile, writeFile } from 'node:fs/promises'

const outdir = 'internal/gantry/web'
await build({
  entryPoints: ['console/console.tsx'],
  outdir,
  bundle: true,
  minify: true,
  format: 'esm',
  target: 'es2022',
  loader: { '.woff2': 'dataurl' },
  define: { 'process.env.NODE_ENV': '"production"' },
  legalComments: 'inline',
})
const packages = [
  'react',
  'react-dom',
  'scheduler',
  'lucide-react',
  '@fontsource-variable/newsreader',
  '@fontsource-variable/public-sans',
  '@fontsource/ibm-plex-mono',
]
const notices = await Promise.all(
  packages.map(async (name) => name + '\n' + (await readFile('node_modules/' + name + '/LICENSE', 'utf8'))),
)
await writeFile(outdir + '/licenses.txt', notices.join('\n\n'))
