import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { expect, it, onTestFinished, vi } from 'vitest'
import { Catalog, read, sha, sourceMetadata } from './catalog'
import { Embedded, mappedSources } from './embedded'
import { Review, signals, sourceMap } from './signals'
import { checkReviewed, isSourceEntry, packagePath, packageTexts } from './packages'
import { cssImages } from './build'

function temp() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'web-notices-'))
  onTestFinished(() => fs.rmSync(dir, { recursive: true, force: true }))
  return dir
}
it('resolves scoped and nested packages without flattening copies', () => {
  expect(packagePath('node_modules/@scope/a/lib/index.js?x')).toEqual({
    root: 'node_modules/@scope/a',
    entry: 'lib/index.js',
  })
  expect(packagePath('C:\\a\\node_modules\\b\\node_modules\\q\\x.js')).toEqual({
    root: 'C:/a/node_modules/b/node_modules/q',
    entry: 'x.js',
  })
  expect(packagePath('src/node_modules-old/test.ts')).toBeUndefined()
})
it('keeps distinct versions and original bytes while deduplicating text', () => {
  const catalog = new Catalog()
  const files = [{ value: 'rights\r\n', label: 'LICENSE' }]
  for (const version of ['2', '1']) catalog.add({ name: 'x', version, license: 'MIT', kind: 'package' }, version, files)
  const out = catalog.output()
  expect(out.text).toBe('x 1 MIT\n\nLICENSE\nrights\r\n\n\nx 2 MIT\n\nLICENSE\nrights\r\n\n')
  expect(Object.keys(JSON.parse(out.json).texts)).toEqual([sha('rights\r\n')])
})
it('rejects notice-only packages, symlinks, missing or broken texts', () => {
  const dir = temp()
  fs.writeFileSync(path.join(dir, 'NOTICE'), 'notice')
  const entry = { name: 'x', version: '1', license: 'MIT', kind: 'package' } as const
  expect(() => new Catalog().add(entry, 'hash', packageTexts(dir, 'MIT'))).toThrow()
  expect(() => read(dir, '../NOTICE')).toThrow()
  fs.symlinkSync('NOTICE', path.join(dir, 'LICENSE'))
  expect(() => packageTexts(dir, 'MIT')).toThrow()
  fs.writeFileSync(path.join(dir, 'invalid'), Buffer.from([255]))
  expect(() => read(dir, 'invalid')).toThrow()
})
it('identifies previously unseen attribution signals without reading paths from maps', () => {
  expect(signals('/* Copyright 2018 Example */\n// @license other')).toHaveLength(2)
  expect(signals('var a = 1; /*! @license sample */ /** Copyright Alice Inc. */')).toHaveLength(2)
  const sources = ['../node_modules/x/node_modules/@scope/c/index.js', '../src/main.js']
  expect(mappedSources({ sources, sourcesContent: ['x', 'y'] }, '@scope/c').size).toBe(0)
  expect(signals('// import module example')).toEqual([])
  expect(cssImages('url("data:image/svg+xml,(a)") url(/a)')).toEqual([sha('data:image/svg+xml,(a)')])
  expect([...mappedSources({ sources, sourcesContent: ['text', 'local'] })]).toEqual([
    ['@scope/c', new Map([[sources[0], sha('text')]])],
  ])
  expect(() => mappedSources({ sources })).toThrow()
  const dir = temp()
  fs.writeFileSync(path.join(dir, 'a.js.map'), JSON.stringify({ sources, sourcesContent: ['text', 'local'] }))
  const embedded = new Embedded('legal')
  expect(() =>
    embedded.inspect(new Catalog(), 'id', sourceMap(dir, 'a.js', '')!, 'unknown', 'integrity', 'a.js'),
  ).toThrow()
  expect(() => embedded.finish('0')).toThrow()
})
it('blocks changes to reviewed rules, text and bundled inputs', () => {
  const dir = temp()
  fs.copyFileSync('legal/AUTHORS', path.join(dir, 'AUTHORS'))
  fs.cpSync('legal/embedded', path.join(dir, 'embedded'), { recursive: true })
  const file = path.join(dir, 'embedded/rules.json')
  const rules = JSON.parse(fs.readFileSync(file, 'utf8'))
  const rule = rules[0]
  const entry = path.join(dir, rule.entry)
  fs.mkdirSync(path.dirname(entry), { recursive: true })
  fs.writeFileSync(
    entry + '.map',
    JSON.stringify({ sources: ['node_modules/' + rule.part + '/file.js'], sourcesContent: ['different'] }),
  )
  expect(() =>
    new Embedded(dir).inspect(
      new Catalog(),
      'id',
      sourceMap(dir, rule.entry, '')!,
      rule.carrier,
      rule.integrity,
      rule.entry,
    ),
  ).toThrow(/changed/)
  rule.license = 'other'
  fs.writeFileSync(file, JSON.stringify(rules))
  expect(() => new Embedded(dir)).toThrow()
})
it('requires a valid source before advertising a release', () => {
  expect(() => sourceMetadata({ SKADIA_RELEASE: '1' })).toThrow()
  expect(() => sourceMetadata({ SKADIA_SOURCE_URL: 'https://user@example.org/path' })).toThrow()
  const env = {
    SKADIA_SOURCE_URL: 'https://code.example.org/tree/' + 'a'.repeat(40),
    SKADIA_RELEASE: '1',
    VITE_SKADIA_GIT_COMMIT: 'a'.repeat(40),
  }
  expect(sourceMetadata(env).release).toBe('1')
  expect(() => sourceMetadata({ ...env, VITE_SKADIA_GIT_COMMIT: 'abc1234' })).toThrow()
  for (const path of [
    '/',
    '/owner/project',
    '/owner/project/archive/refs/heads/main.zip',
    '/tree/main',
    '/tree/main/' + env.VITE_SKADIA_GIT_COMMIT,
    '/commit/' + 'b'.repeat(40),
  ])
    expect(() => sourceMetadata({ ...env, SKADIA_SOURCE_URL: 'https://code.example.org' + path })).toThrow()
})

it('requires review for a new attribution inside an existing package', () => {
  const root = temp()
  fs.mkdirSync(path.join(root, 'legal'))
  fs.writeFileSync(path.join(root, 'legal/markers.json'), '{}')
  fs.writeFileSync(path.join(root, 'legal/contributions.json'), '["node_modules/sample"]')
  const review = new Review()
  review.inspect('sample', '1.0.0', 'index.js', '// sample')
  review.check(root, ['node_modules/sample'])
  review.inspect('sample', '1.0.0', 'index.js', '', {
    sources: ['src/index.js'],
    sourcesContent: ['/*! @license newly embedded */'],
  })
  expect(() => review.check(root, ['node_modules/sample'])).toThrow(/sample/)
})

it('requires review for changed terms, not for a new version or file name', () => {
  const root = temp()
  fs.mkdirSync(path.join(root, 'legal'))
  fs.writeFileSync(path.join(root, 'legal/contributions.json'), '["node_modules/sample"]')
  const reviewed = sha([sha('/** sample v<version> | @license MIT */')].join())
  fs.writeFileSync(path.join(root, 'legal/markers.json'), JSON.stringify({ sample: reviewed }))
  const check = (version: string, entry: string, notice: string) => {
    const review = new Review()
    review.inspect('sample', version, entry, notice)
    review.check(root, ['node_modules/sample'])
  }
  check('1.0.0', 'chunk-A.js', '/** sample v1.0.0 | @license MIT */')
  check('1.1.0', 'chunk-B.js', '/** sample v1.1.0 | @license MIT */')
  expect(() => check('1.1.0', 'chunk-B.js', '/** sample v1.1.0 | @license GPL */')).toThrow(/sample/)
  expect(() => check('1.1.0', 'chunk-B.js', '/** sample v1.1.0 | @license MIT */ /** (c) Other */')).toThrow(/sample/)
  expect(() => check('1.1.0', 'chunk-B.js', '// no notice left')).toThrow(/sample/)
})

it('requires review when one of several files or copies loses its notice', () => {
  const root = temp()
  const copies = ['node_modules/sample', 'node_modules/other/node_modules/sample']
  fs.mkdirSync(path.join(root, 'legal'))
  fs.writeFileSync(path.join(root, 'legal/contributions.json'), JSON.stringify(copies))
  const notice = '/** @license MIT */'
  const reviewed = sha([sha(notice), sha(notice)].join())
  fs.writeFileSync(
    path.join(root, 'legal/markers.json'),
    JSON.stringify(Object.fromEntries(copies.map(copy => [copy, reviewed]))),
  )
  const check = (without?: string) => {
    const review = new Review()
    for (const copy of copies)
      for (const file of ['a.js', 'b.js'])
        review.inspect(copy, '1.0.0', file, without === copy + '/' + file ? '' : notice)
    review.check(root, copies)
  }
  check()
  for (const copy of copies) expect(() => check(copy + '/b.js')).toThrow(copy)
})

it('requires review when the terms or the reviewed file of a package change', () => {
  const rule = { license: 'MIT', reason: 'Contains foreign code.', files: { LICENSE: sha('terms') }, hash: sha('code') }
  const terms = { label: 'LICENSE', value: 'terms' }
  const found = { license: 'MIT', files: [terms], entry: 'code' }
  expect(() => checkReviewed('sample', rule, found)).not.toThrow()
  for (const change of [
    { license: 'GPL-3.0-only' },
    { files: [{ ...terms, value: 'other terms' }] },
    { files: [terms, { label: 'NOTICE', value: 'credit' }] },
    { files: [] },
    { entry: 'other code' },
  ])
    expect(() => checkReviewed('sample', rule, { ...found, ...change })).toThrow(/sample/)
})

it('recognizes short license banners and line comments adjacent to code', () => {
  for (const marker of ['/*! Foo v3 | (c) Nobody | MIT License */', '/*! MIT License */', '{}// Copyright Y'])
    expect(signals(marker)).toHaveLength(1)
})

it.each(['jsx', 'mts', 'cts'])('scans .%s modules and their source maps', ext => {
  expect(isSourceEntry('module.' + ext)).toBe(true)
})
it('detects a license comment directly after a call', () => {
  expect(signals('x()// @license NewCode')).toHaveLength(1)
})

it('reads the opened license even when its directory entry is replaced', () => {
  const dir = temp()
  const file = path.join(dir, 'LICENSE')
  fs.writeFileSync(file, 'original')
  const originalRead = fs.readFileSync
  const spy = vi.spyOn(fs, 'readFileSync').mockImplementationOnce((input, options) => {
    fs.renameSync(file, file + '.old')
    fs.writeFileSync(file, 'replacement')
    return originalRead(input, options)
  })
  try {
    expect(read(dir, 'LICENSE')).toBe('original')
  } finally {
    spy.mockRestore()
  }
  expect(read(dir, 'LICENSE')).toBe('replacement')
})
