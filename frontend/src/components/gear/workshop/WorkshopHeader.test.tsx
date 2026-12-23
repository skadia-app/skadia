import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import type { ComponentProps } from 'react'
import { beforeEach, expect, it, vi } from 'vitest'
import type { Gear } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { useWorkshopSelection } from './selection'
import { WorkshopHeader } from './WorkshopHeader'
import { downloadGearDocument } from '@/api/gear'

vi.mock('@/api/gear', () => ({ downloadGearDocument: vi.fn(() => Promise.resolve(new Blob(['x']))) }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'imperial' }),
}))

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

const gear: Gear = {
  id: 'bicycle',
  name: 'Touring bicycle',
  user_id: 'owner',
  type: 'bike',
  applicable_sport_predicates: [],
  total_distance_m: 0,
  total_elevation_gain_m: 0,
  total_elevation_loss_m: 0,
  total_time_s: 0,
  total_moving_time_s: 0,
  total_activities: 0,
  is_retired: false,
  status: 'active',
  created_at: '2024-01-01T00:00:00Z',
}

function renderHeader(props: Partial<ComponentProps<typeof WorkshopHeader>> & { gear?: Gear }, address = '/gear') {
  function Page() {
    return (
      <WorkshopHeader
        gear={gear}
        selection={useWorkshopSelection('UTC', new Date('2026-03-30T00:00:00Z'))}
        inventoryHref="/gear"
        {...props}
      />
    )
  }
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[address]}>
        <Page />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const totals = {
  distance_m: { value: 120000 },
  elevation_gain_m: { value: 1500 },
  elevation_loss_m: { value: 1400 },
  moving_time_s: { value: 36000 },
  activity_count: { value: 34 },
} as never

it('shows the scope between the workshop and the equipment name and links it to the filtered list', () => {
  renderHeader({
    scopeHref: '/gear?type=bike',
    equipment: [gear, { id: 'shoes', name: 'Trail shoes' }],
    onEquipmentChange: vi.fn(),
  })
  expect(screen.getByRole('link', { name: 'Bikes' }).getAttribute('href')).toBe('/gear?type=bike')
})

it('leads with the days of use and the uses of equipment that measures no distance', () => {
  const used = { ...(totals as object), use_days: { value: 12 } } as never
  const labels = () => screen.getAllByRole('term').map(term => term.textContent)
  const { unmount } = renderHeader({ gear: { ...gear, type: 'climb.harness', scope: 'climb' }, totals: used })
  expect(labels().slice(0, 2)).toEqual(['Days of use', 'Activities'])
  expect(screen.getByText('12 days')).toBeTruthy()
  unmount()
  renderHeader({ totals: used })
  expect(labels().at(0)).toBe('Distance')
  expect(labels().at(-1)).toBe('Days of use')
})

it('offers adding equipment from the picker without switching away', () => {
  const onAdd = vi.fn()
  const onEquipmentChange = vi.fn()
  renderHeader({ equipment: [gear], onEquipmentChange, onAddEquipment: onAdd })
  const picker = screen.getByRole('combobox', { name: 'Switch equipment' })
  fireEvent.change(picker, { target: { value: '__add-equipment__' } })
  expect(onAdd).toHaveBeenCalledOnce()
  expect(onEquipmentChange).not.toHaveBeenCalled()
  expect(screen.getByRole('option', { name: /Add gear/ })).toBeTruthy()
})

it('names the activity count after the equipment scope', () => {
  const { unmount } = renderHeader({ totals })
  expect(screen.getByText('Rides')).toBeTruthy()
  expect(screen.getByText('34')).toBeTruthy()
  unmount()
  renderHeader({ totals, gear: { ...gear, type: 'shoes.running', scope: 'shoes' } })
  expect(screen.getByText('Runs')).toBeTruthy()
})

it('keeps the main metric and one more on phones, two more from 390 px and all five from the tablet width', () => {
  renderHeader({ totals })
  const items = screen.getAllByText(/^(Distance|Elevation gain|Elevation loss|Moving time|Rides)$/)
  // The label sits in the term next to the icon phones show instead; the entry is the term's parent.
  const classes = items.map(item => item.parentElement?.parentElement?.className ?? '')
  expect(items).toHaveLength(5)
  for (const item of items) expect(item.className).toBe('max-sm:sr-only')
  expect(classes[0]).toBe('items-center gap-1 sm:block flex')
  expect(classes[1]).toBe('items-center gap-1 sm:block flex')
  expect(classes[2]).toBe('items-center gap-1 sm:block hidden min-[390px]:flex')
  expect(classes[3]).toBe('items-center gap-1 sm:block hidden sm:block')
  expect(classes[4]).toBe('items-center gap-1 sm:block hidden sm:block')
})

it('folds the period behind a button naming the period on phones', () => {
  renderHeader({ totals })
  const toggle = screen.getByRole('button', { name: /^All time · Usage period$/ })
  expect(toggle.className).toContain('sm:hidden')
  const range = document.getElementById(toggle.getAttribute('aria-controls') ?? '') as HTMLElement
  expect(range.className).toContain('max-sm:hidden')
  fireEvent.click(toggle)
  expect(toggle.getAttribute('aria-expanded')).toBe('true')
  expect(range.className).not.toContain('max-sm:hidden')
})

it('keeps a chosen period visible on phones without the folding button', () => {
  renderHeader({ totals: { ...(totals as object), activity_count: { value: 0 } } as never })
  expect(screen.queryByRole('button', { name: /All time · Usage period/ })).toBeNull()
  expect(screen.getByRole('combobox', { name: 'Usage period' }).closest('[id]')?.className).not.toContain(
    'max-sm:hidden',
  )
})

it('explains distance without any activity by the opening balance it contains', () => {
  const at = '2026-01-10T12:00:00Z'
  renderHeader({
    totals: {
      distance_m: { value: 1609344, opening: { at, value: 1609344 } },
      moving_time_s: { value: 180000, opening: { at, value: 180000 } },
      activity_count: { value: 0 },
    } as never,
  })
  expect(screen.getByText(/^Opening balance 1,000(\.0)? mi · 50 hr on Jan 10, 2026$/)).toBeTruthy()
  expect(screen.getByRole('status').textContent).toBe('No activities assigned yet.')
})

it('names a past day only while the page shows one, since the day is chosen in the history', () => {
  const { unmount } = renderHeader({ totals })
  expect(screen.queryByRole('button', { name: /equipment on/i })).toBeNull()
  unmount()
  renderHeader({ totals }, '/gear?asOf=2026-03-01')
  expect(screen.getByRole('button', { name: 'Equipment on Mar 1, 2026' })).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'Current equipment' }))
  expect(screen.queryByRole('button', { name: /equipment on/i })).toBeNull()
})

it('gives the equipment picker the full width of a row on phones', () => {
  renderHeader({
    scopeHref: '/gear?type=bike',
    equipment: [gear, { id: 'shoes', name: 'Trail shoes' }],
    onEquipmentChange: vi.fn(),
    onEdit: vi.fn(),
    onStatusChange: vi.fn(),
  })
  const picker = screen.getByRole('combobox', { name: 'Switch equipment' })
  expect(picker).toHaveClass('max-sm:grow')
  expect(picker.parentElement).toHaveClass('max-sm:w-full')
  expect(picker.parentElement).not.toContainElement(screen.getByRole('button', { name: 'Edit' }))
})

it('shows the photo the equipment row names, or a drawing without one', async () => {
  URL.createObjectURL = vi.fn(() => 'blob:photo')
  URL.revokeObjectURL = vi.fn()
  const { unmount } = renderHeader({ gear, photoDocumentId: 'photo-1' })
  await waitFor(() => expect(document.querySelector('img')).toHaveAttribute('src', 'blob:photo'))
  expect(downloadGearDocument).toHaveBeenCalledExactlyOnceWith('photo-1')
  unmount()
  renderHeader({ gear })
  expect(document.querySelector('img')).toBeNull()
})
