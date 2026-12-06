// Bundles src/main.js and copies the static files into dist/, which the Go
// binary embeds. Run: npm run build   (or npm run watch while developing)
import * as esbuild from 'esbuild';
import { cpSync, mkdirSync } from 'node:fs';

const watch = process.argv.includes('--watch');
mkdirSync('dist', { recursive: true });
const copy = () => {
  cpSync('index.html', 'dist/index.html');
  cpSync('styles.css', 'dist/styles.css');
  cpSync('icon.svg', 'dist/icon.svg');
};
const opts = {
  entryPoints: ['src/main.js'],
  bundle: true,
  format: 'esm',
  target: 'es2022',
  outfile: 'dist/app.js',
  minify: !watch,
  sourcemap: watch ? 'inline' : false,
  legalComments: 'none',
  plugins: [{ name: 'copy', setup(b) { b.onEnd(copy); } }],
};
if (watch) {
  const ctx = await esbuild.context(opts);
  await ctx.watch();
  console.log('watching…');
} else {
  await esbuild.build(opts);
}
