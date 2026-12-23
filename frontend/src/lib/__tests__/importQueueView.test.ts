import { describe, expect, it } from 'vitest'
import type { ImportQueueItem } from '@/api/importQueue'
import { importQueueFilters, importQueueView } from '@/lib/importQueueView'

const item = (id: string, item_type: string, created_at: string, started_at?: string) =>
  ({ id, item_type, created_at, activity_summary: started_at ? { started_at } : undefined }) as ImportQueueItem

const items = [
  item('image', 'image_no_exif', '2026-05-04T10:00:00Z'),
  item('old-ride', 'sport_conflict', '2026-05-03T10:00:00Z', '2024-01-01T10:00:00Z'),
  item('new-ride', 'sport_conflict', '2026-05-02T10:00:00Z', '2026-05-01T10:00:00Z'),
  item('future-type', 'something_new', '2026-05-05T10:00:00Z'),
  item('second-image', 'image_no_match', '2026-05-01T10:00:00Z'),
]
const ids = (list: ImportQueueItem[]) => list.map(entry => entry.id)

describe('import queue view', () => {
  it('offers only filters with entries and counts unknown types under all', () => {
    expect(importQueueFilters(items)).toEqual([
      { filter: 'all', count: 5 },
      { filter: 'sportConflicts', count: 2 },
      { filter: 'images', count: 2 },
    ])
  })

  it('sorts by import date', () => {
    expect(ids(importQueueView(items, 'all', 'importDate'))).toEqual([
      'future-type',
      'image',
      'old-ride',
      'new-ride',
      'second-image',
    ])
  })

  it('sorts by activity date with entries without an activity last', () => {
    expect(ids(importQueueView(items, 'all', 'activityDate'))).toEqual([
      'new-ride',
      'old-ride',
      'future-type',
      'image',
      'second-image',
    ])
    expect(ids(importQueueView(items, 'images', 'activityDate'))).toEqual(['image', 'second-image'])
  })
})
