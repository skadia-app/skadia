import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import type { Tag } from '@/api/tags'
import { i18n } from '@/i18n/i18n'
import IndoorAssignPanel from './IndoorAssignPanel'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const activities = [
  { id: 'swim', title: 'Morning laps', sport_type: 'swimming', started_at: '2025-01-02T10:00:00Z' },
  { id: 'lift', title: 'Leg day', sport_type: 'strength_training', started_at: '2025-01-01T10:00:00Z' },
]
const gym = { id: 'gym', name: 'Test gym', color: '#000000', lat: 1, lng: 2, activity_count: 0 } as Tag

const assignment = vi.fn()
const posts = () =>
  vi
    .mocked(apiClient)
    .mock.calls.filter(([, options]) => options?.method === 'POST')
    .map(([path, options]) => [path, options!.body])

async function renderPanel() {
  const onDragStateChange = vi.fn()
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <IndoorAssignPanel
        locationTags={[gym]}
        onClose={vi.fn()}
        onPickLocation={vi.fn()}
        onDragStateChange={onDragStateChange}
      />
    </QueryClientProvider>,
  )
  await screen.findByText('Leg day')
  return { onDragStateChange }
}

const row = (title: string) => screen.getByText(title).closest('label')!
const checkbox = (title: string) => row(title).querySelector('input')!
const assignButton = () => screen.getByRole('button', { name: i18n.t('indoorAssign.assign') })

beforeEach(async () => {
  await i18n.changeLanguage('en')
  assignment.mockReset().mockResolvedValue(undefined)
  vi.mocked(apiClient)
    .mockReset()
    .mockImplementation(async <T,>(path: string) => {
      if (path.startsWith('/activities?')) return { activities } as T
      if (path.endsWith('/assign-activities')) return assignment() as T
      return {} as T
    })
})
afterEach(cleanup)

it('filters the activities without a location and selects what is shown', async () => {
  await renderPanel()
  const path = vi.mocked(apiClient).mock.calls[0][0]
  expect(path).toContain('has_gps=false')
  expect(path).toContain('has_location=false')
  fireEvent.change(screen.getByPlaceholderText(i18n.t('indoorAssign.searchPlaceholder')), { target: { value: 'LEG' } })
  expect(screen.queryByText('Morning laps')).toBeNull()
  fireEvent.click(screen.getByLabelText(i18n.t('indoorAssign.selectAll', { count: 1 })))
  fireEvent.change(screen.getByPlaceholderText(i18n.t('indoorAssign.searchPlaceholder')), { target: { value: '' } })
  expect(checkbox('Leg day').checked).toBe(true)
  expect(checkbox('Morning laps').checked).toBe(false)
  // Selected rows come first.
  expect(row('Leg day').compareDocumentPosition(row('Morning laps'))).toBe(Node.DOCUMENT_POSITION_FOLLOWING)
  fireEvent.change(screen.getByDisplayValue(i18n.t('indoorAssign.allSports')), { target: { value: 'swimming' } })
  expect(screen.queryByText('Leg day')).toBeNull()
})

it('drags the row itself, or the whole selection if it is part of it', async () => {
  const { onDragStateChange } = await renderPanel()
  const drag = (title: string) => {
    const dataTransfer = { setData: vi.fn(), effectAllowed: '' }
    fireEvent.dragStart(row(title), { dataTransfer })
    expect(dataTransfer.effectAllowed).toBe('copy')
    expect(onDragStateChange).toHaveBeenLastCalledWith(true)
    fireEvent.dragEnd(row(title))
    expect(onDragStateChange).toHaveBeenLastCalledWith(false)
    const [type, ids] = dataTransfer.setData.mock.calls[0]
    expect(type).toBe('application/skadia-activities')
    return JSON.parse(ids)
  }
  expect(row('Leg day')).toHaveAttribute('draggable', 'true')
  expect(drag('Leg day')).toEqual(['lift'])
  fireEvent.click(checkbox('Morning laps'))
  expect(drag('Leg day')).toEqual(['lift'])
  fireEvent.click(checkbox('Leg day'))
  expect(drag('Leg day')).toEqual(['swim', 'lift'])
})

it('assigns the selection to the chosen location and keeps it after an error', async () => {
  assignment.mockRejectedValueOnce(new Error('offline'))
  await renderPanel()
  fireEvent.click(checkbox('Leg day'))
  expect(assignButton()).toBeDisabled()
  const location = screen.getByDisplayValue(i18n.t('indoorAssign.assignToLocationPlaceholder'))
  fireEvent.change(location, { target: { value: 'gym' } })
  fireEvent.click(assignButton())
  await screen.findByText(/offline/)
  expect(checkbox('Leg day').checked).toBe(true)
  const request = ['/tags/gym/assign-activities', { activity_ids: ['lift'] }]
  expect(posts()).toEqual([request])
  fireEvent.click(assignButton())
  await waitFor(() => expect(checkbox('Leg day').checked).toBe(false))
  expect(location).toHaveValue('')
  expect(posts()).toEqual([request, request, ['/tags/gym/sync-location', undefined]])
})
