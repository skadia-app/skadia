import { beforeEach, describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { importSourceLabel } from '@/lib/importSource'

describe('importSourceLabel', () => {
  beforeEach(() => i18n.changeLanguage('en'))

  it.each([
    ['strava', 'Strava'],
    ['fit', 'FIT file'],
    ['gpx', 'GPX file'],
    ['tcx', 'TCX file'],
    ['private_backend_source', 'Unknown source'],
    ['constructor', 'Unknown source'],
    [undefined, 'Unknown source'],
  ])('names %s', (source, label) => {
    expect(importSourceLabel(source, i18n.t)).toBe(label)
  })
})
