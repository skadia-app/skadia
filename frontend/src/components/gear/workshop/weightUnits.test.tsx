import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { fakeRow } from '@/test/workshopFakeServer'
import { PartEditor } from './PartEditor'

vi.mock('@/components/gear/detail/GearImages', () => ({ GearImagesSection: () => null }))
vi.mock('@/components/GearDocumentSection', () => ({ default: () => null }))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

const at = '2026-03-19T13:00:00Z'
beforeEach(async () => {
  await i18n.changeLanguage('en')
})
const weighing = (row: WorkshopRow, weightG: number): WorkshopRow => ({
  ...row,
  identity: { ...row.identity!, scope: row.target.kind === 'gear' ? 'bike' : undefined, weightG },
})
const client = new QueryClient()

it('shows the weight of the newest data once a part is loaded again', () => {
  const part = weighing(fakeRow('part', 'a', 'Saddle', 'bike.saddle'), 200)
  const editor = (row: WorkshopRow) => (
    <QueryClientProvider client={client}>
      <PartEditor
        intent="edit"
        row={row}
        at={at}
        equipment={[]}
        inventory={[row]}
        renderTime={() => null}
        onCancel={vi.fn()}
        onReview={vi.fn()}
      />
    </QueryClientProvider>
  )
  const { rerender } = render(editor(part))
  fireEvent.change(screen.getByLabelText('Weight (lb)'), { target: { value: '2' } })
  rerender(editor(weighing(part, 300)))
  fireEvent.click(screen.getByRole('button', { name: 'Discard edits and load details for this time' }))
  expect(screen.getByLabelText('Weight (lb)')).toHaveValue('0.6614')
})
