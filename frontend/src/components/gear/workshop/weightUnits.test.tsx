import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { WorkshopRow } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { detailProps } from '@/test/workshopDetailFixtures'
import { fakeRow } from '@/test/workshopFakeServer'
import { EquipmentOverview } from './detail/EquipmentOverview'
import { EquipmentEditor } from './equipment/EquipmentEditor'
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

it('takes and shows the weight of equipment in pounds', () => {
  const review = vi.fn()
  const row = weighing(fakeRow('gear', 'a', 'Bike', 'bike', { scope: 'bike' }), 8000)
  render(
    <QueryClientProvider client={client}>
      <EquipmentEditor intent="edit" row={row} at={at} zone="UTC" onReview={review} onClose={vi.fn()} />
    </QueryClientProvider>,
  )
  const weight = screen.getByLabelText('Weight (lb)')
  expect(weight).toHaveValue('17.637')
  fireEvent.change(weight, { target: { value: '20,5' } })
  expect(weight).toHaveValue('20,5')
  fireEvent.click(screen.getByRole('button', { name: 'Review changes' }))
  expect(review.mock.calls[0][0][0].data.identity.weightG).toBe(9299)
})

it('names the weight of equipment in pounds on its page', () => {
  const props = detailProps()
  render(<EquipmentOverview {...props} gear={{ ...props.gear, weight_g: 8000 }} />)
  expect(screen.getByText('Weight').nextElementSibling).toHaveTextContent('17.637 lb')
})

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
