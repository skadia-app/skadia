import type { ImportQueueItem } from '@/api/importQueue'

export type ImportQueueFilter = 'all' | 'sportConflicts' | 'images' | 'pdfs' | 'duplicates' | 'errors'
export type ImportQueueSort = 'importDate' | 'activityDate'

const TYPES: Record<Exclude<ImportQueueFilter, 'all'>, readonly ImportQueueItem['item_type'][]> = {
  sportConflicts: ['sport_conflict'],
  images: ['image_no_exif', 'image_ambiguous', 'image_no_match'],
  pdfs: ['pdf_untyped'],
  duplicates: ['duplicate'],
  errors: ['import_error'],
}

function matches(item: ImportQueueItem, filter: ImportQueueFilter): boolean {
  return filter === 'all' || TYPES[filter].includes(item.item_type)
}

/** The filters that show something, with their number of entries. */
export function importQueueFilters(items: ImportQueueItem[]): Array<{ filter: ImportQueueFilter; count: number }> {
  return (['all', ...Object.keys(TYPES)] as ImportQueueFilter[])
    .map(filter => ({ filter, count: items.filter(item => matches(item, filter)).length }))
    .filter(({ count }) => count > 0)
}

/**
 * Entries of a filter, newest first. Entries without an activity have no
 * activity date and follow the others by their import date.
 */
export function importQueueView(
  items: ImportQueueItem[],
  filter: ImportQueueFilter,
  sort: ImportQueueSort,
): ImportQueueItem[] {
  const byImport = (a: ImportQueueItem, b: ImportQueueItem) => Date.parse(b.created_at) - Date.parse(a.created_at)
  const started = (item: ImportQueueItem) => Date.parse(item.activity_summary?.started_at ?? '') || -Infinity
  return items
    .filter(item => matches(item, filter))
    .sort((a, b) => {
      if (sort === 'importDate' || started(a) === started(b)) return byImport(a, b)
      return started(b) - started(a)
    })
}
