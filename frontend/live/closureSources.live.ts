// Asks the sources of trail closures whether their notices may still be used
// freely: whether the terms still say what was read, and whether every notice
// has a license that was checked for its publisher.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { describe, it } from 'vitest'
import { load, passageOf, wording } from './mapServices'

interface Dataset {
  title: string
  url: string
  terms: string
}

interface Source {
  name: string
  api: string
  terms: { page: string; texts: string[] }[]
  licenses: { name: string; uri: string }[]
  publishers: { id: number; licenses: string[]; datasets?: Dataset[] }[]
}

// Read and not imported: the images build the frontend without the server beside it.
const TERMS = path.resolve(import.meta.dirname, '../../services/api/internal/geonotice/sources.json')
const { sources }: { sources: Source[] } = JSON.parse(readFileSync(TERMS, 'utf8'))

interface Notice {
  license: { name: string; uri: string } | null
  source_id: number
}

interface Page {
  count: number
  next: string | null
  results: Notice[]
}

async function json<T>(address: string): Promise<T> {
  const response = await load(address)
  if (!response.ok) throw new Error(`${address}: HTTP ${response.status}`)
  return (await response.json()) as T
}

describe.each(sources)('$name', ({ api, terms: pages, licenses, publishers }) => {
  it.for(pages)('still says on $page what was read', async ({ page, texts }, { expect }) => {
    for (const text of texts) expect(await passageOf(page, text), text).toBe(wording(text))
  })

  it('names only publishers and licenses that were checked', { timeout: 300_000 }, async ({ expect }) => {
    const known = new Set(
      publishers.flatMap(publisher =>
        publisher.licenses.map(name => {
          const license = licenses.find(checked => checked.name === name)
          return `publisher ${publisher.id}: ${name} ${license?.uri}`
        }),
      ),
    )
    const found = new Set<string>()
    let read = 0
    for (let page = 1; ; page++) {
      const answer = await json<Page>(`${api}closures-and-notices?fields=license,source_id&page=${page}`)
      for (const { license, source_id } of answer.results) {
        found.add(`publisher ${source_id}: ${license?.name} ${license?.uri}`)
      }
      read += answer.results.length
      if (!answer.next) break
    }
    expect(read).toBeGreaterThan(0)
    expect([...found].filter(pair => !known.has(pair))).toEqual([])
  })
})

/** Datasets that a publisher offers itself in the Swiss catalog, with the terms that were checked. */
const DATASETS = sources.flatMap(({ publishers }) => publishers.flatMap(({ datasets = [] }) => datasets))

it.for(DATASETS)('$title has the terms that were read', async ({ title, url, terms: checked }, { expect }) => {
  const id = new URL(url).pathname.split('/').pop()
  const { result } = await json<{ result: { title: { de: string }; resources: { license: string }[] } }>(
    `https://ckan.opendata.swiss/api/3/action/package_show?id=${id}`,
  )
  expect(result.title.de).toBe(title)
  expect(new Set(result.resources.map(({ license }) => license))).toEqual(new Set([checked]))
})
