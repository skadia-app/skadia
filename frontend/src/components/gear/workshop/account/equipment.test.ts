import { expect, it } from 'vitest'
import { noticeCounts } from '@/test/noticeCounts'
import type { NoticeCounts, NoticePage } from '@/api/workshop'
import { byAttention } from './equipment'

const page = (counts: Partial<NoticeCounts>): NoticePage => ({ counts: noticeCounts(counts), matches: 0, rows: null })

it('puts equipment with due maintenance first, then due soon, and keeps the order otherwise', () => {
  const rows = [
    { id: 'quiet' },
    { id: 'soon', notices: page({ open: 1, dueSoon: 1 }) },
    { id: 'closed', notices: page({ all: 1, current: 1 }) },
    { id: 'overdue', notices: page({ open: 3, due: 1, dueSoon: 2 }) },
    { id: 'quiet-too' },
    { id: 'worn', notices: page({ open: 1, due: 1, measurements: 1 }) },
  ]
  expect(byAttention(rows).map(row => row.id)).toEqual(['overdue', 'worn', 'soon', 'quiet', 'closed', 'quiet-too'])
})
