import { spawnSync } from 'node:child_process'
import { hash } from 'node:crypto'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { gzipSync } from 'node:zlib'
import { expect, it, onTestFinished } from 'vitest'

const frontend = path.resolve(import.meta.dirname, '..')
const manifestName = 'basemap-assets.manifest.json'
const script = 'scripts/fetch-basemap-assets.mjs'
const source = 'legal/sprites.txt'
const manifest = JSON.parse(fs.readFileSync(path.join(frontend, manifestName), 'utf8'))
const sprite = `sprites/${manifest.spriteVersion}/dark.bin`
const license = `sprites/${manifest.spriteVersion}/LICENSE.txt`
const assets = { 'fonts/OFL.txt': 'font license', [sprite]: 'sprite' }

// A tiny tar.gz with only the fields read by the downloader, without a sprite license.
function archive(entries) {
  const blocks = []
  for (const [file, text] of Object.entries(entries)) {
    const header = Buffer.alloc(512)
    header.write(`assets/${file}`)
    header.write(text.length.toString(8), 124)
    header.write('0', 156)
    const data = Buffer.alloc(512)
    data.write(text)
    blocks.push(header, data)
  }
  return gzipSync(Buffer.concat(blocks))
}

function fixture(overrides = {}) {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'basemap-assets-'))
  onTestFinished(() => fs.rmSync(cwd, { force: true, recursive: true }))
  const cache = path.join(cwd, 'cache', manifest.version)
  const target = path.join(cwd, 'public', 'basemap-assets', manifest.version)
  const readTarget = file => fs.readFileSync(path.join(target, file), 'utf8')
  const downloadMarker = path.join(cwd, 'downloaded')
  const write = (file, bytes) => {
    const dest = path.resolve(cwd, file)
    fs.mkdirSync(path.dirname(dest), { recursive: true })
    fs.writeFileSync(dest, bytes)
  }
  function populate(dir) {
    for (const [file, text] of Object.entries(assets)) write(path.join(dir, file), text)
  }

  for (const file of [script, source]) write(file, fs.readFileSync(path.join(frontend, file)))
  const fixtureManifest = {
    ...manifest,
    fonts: {},
    fontsLicenseSha256: hash('sha256', assets['fonts/OFL.txt']),
    sprites: { dark: { '1x': { bin: hash('sha256', assets[sprite]) } } },
    ...overrides,
  }
  write(manifestName, JSON.stringify(fixtureManifest))
  write('fixture-archive', archive(assets))
  write(
    'mock.mjs',
    `
    import fs from 'node:fs'
    globalThis.fetch = () => {
      fs.writeFileSync('downloaded', '')
      return new Response(fs.readFileSync('fixture-archive'))
    }
  `,
  )

  function run({ downloaded = false, error } = {}) {
    fs.rmSync(downloadMarker, { force: true })
    const result = spawnSync(process.execPath, ['--import', './mock.mjs', script], {
      cwd,
      env: { ...process.env, BASEMAP_ASSETS_CACHE_DIR: path.dirname(cache) },
      stdio: ['ignore', 'ignore', 'pipe'],
      encoding: 'utf8',
    })
    const { stderr } = result
    expect(result.error).toBeUndefined()
    expect(result.status, stderr).toBe(error ? 1 : 0)
    expect(fs.existsSync(downloadMarker)).toBe(downloaded)
    if (error) {
      expect(stderr).toContain(error)
    } else {
      for (const [file, text] of Object.entries(assets)) expect(readTarget(file)).toBe(text)
      expect(readTarget(license)).toBe(fs.readFileSync(path.join(cwd, source), 'utf8'))
    }
  }
  return { cache, target, populate, write, readTarget, run }
}

it('changes immutable asset URLs when manifest content changes', () => {
  const { version, ...content } = manifest
  const digest = hash('sha256', JSON.stringify(content))
  expect(version).toBe(`${content.spriteVersion}-${digest.slice(0, 12)}`)
})

it('downloads only archive files on a cold start and verifies a repeat run offline', () => {
  const { run } = fixture()
  run({ downloaded: true })
  run()
})

it('restores a cache with no sprite license and ignores any license supplied by the cache', () => {
  const { populate, cache, target, write, run } = fixture()
  populate(cache)
  run()
  fs.rmSync(target, { recursive: true })
  write(path.join(cache, license), 'unverified')
  run()
})

it('repairs a missing or damaged license in place without replacing intact assets', () => {
  const { populate, target, write, run } = fixture()
  populate(target)
  const inode = fs.statSync(path.join(target, sprite)).ino
  run()
  write(path.join(target, license), 'damaged')
  run()
  expect(fs.statSync(path.join(target, sprite)).ino).toBe(inode)
})

it('downloads a verified replacement for a corrupted cache', () => {
  const { populate, cache, write, run } = fixture()
  populate(cache)
  write(path.join(cache, sprite), 'corrupt')
  run({ downloaded: true })
})

it('leaves the existing target intact when the archive fails verification', () => {
  const { populate, target, write, readTarget, run } = fixture()
  populate(target)
  write(path.join(target, sprite), 'previous')
  write('fixture-archive', archive({ ...assets, [sprite]: 'corrupt' }))
  run({ downloaded: true, error: 'Checksum mismatch' })
  expect(readTarget(sprite)).toBe('previous')
})

it.each(['commit', 'upstreamRepo'])('rejects a changed %s before either cache hit', key => {
  const { populate, cache, target, write, run } = fixture({ [key]: 'changed' })
  populate(cache)
  run({ error: 'does not match pinned source' })
  populate(target)
  write(path.join(target, license), fs.readFileSync(path.join(frontend, source)))
  run({ error: 'does not match pinned source' })
})

it('rejects a damaged local source even with a complete verified target', () => {
  const { populate, cache, write, run } = fixture()
  populate(cache)
  run()
  write(source, 'damaged')
  run({ error: 'Checksum mismatch for legal/sprites.txt' })
})
