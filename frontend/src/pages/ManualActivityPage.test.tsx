import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiError } from '@/api/client'
import { fetchGear } from '@/api/gear'
import { createManualActivity } from '@/api/manualActivity'
import type { Gear } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import ManualActivityPage from './ManualActivityPage'

const mockUserPrefs = vi.hoisted((): { locale: 'de' | 'en'; units: 'metric' | 'imperial' } => ({
  locale: 'en',
  units: 'imperial',
}))

const mockNavigate = vi.hoisted(() => vi.fn())

vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual<typeof import('react-router-dom')>('react-router-dom')
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  }
})

vi.mock('@/api/manualActivity', () => ({
  createManualActivity: vi.fn(async () => ({ id: 'activity-1', status: 'ok' })),
}))

vi.mock('@/api/gear', () => ({
  fetchGear: vi.fn(async () => []),
}))

vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn(async () => []),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => mockUserPrefs,
}))

function renderManualActivityPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })

  render(
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <MemoryRouter>
          <ManualActivityPage />
        </MemoryRouter>
      </ToastProvider>
    </QueryClientProvider>,
  )
  return queryClient
}

function numericField(label: string): HTMLInputElement {
  const field = screen.getByText(label).closest('div')
  if (!field) throw new Error(`Field not found: ${label}`)
  return within(field).getByRole('spinbutton') as HTMLInputElement
}

describe('ManualActivityPage units', () => {
  beforeEach(async () => {
    mockUserPrefs.locale = 'en'
    mockUserPrefs.units = 'imperial'
    mockNavigate.mockReset()
    vi.mocked(createManualActivity).mockClear()
    await i18n.changeLanguage('en')
  })

  it('uses imperial distance and elevation inputs while preserving the meter API contract', async () => {
    renderManualActivityPage()
    const user = userEvent.setup()

    const distanceField = screen.getByText('Distance').closest('div')
    const ascentField = screen.getByText('Ascent').closest('div')
    const descentField = screen.getByText('Descent').closest('div')

    expect(distanceField).not.toBeNull()
    expect(ascentField).not.toBeNull()
    expect(descentField).not.toBeNull()
    expect(within(distanceField!).getByText('mi')).toBeInTheDocument()
    expect(within(ascentField!).getByText('ft')).toBeInTheDocument()
    expect(within(descentField!).getByText('ft')).toBeInTheDocument()

    await user.type(numericField('Distance'), '2')
    await user.type(numericField('Ascent'), '328.084')
    await user.type(numericField('Descent'), '164.042')
    await user.click(screen.getByRole('button', { name: 'Create activity' }))

    await waitFor(() => expect(createManualActivity).toHaveBeenCalledTimes(1))
    const payload = vi.mocked(createManualActivity).mock.calls[0]?.[0]
    expect(payload?.distance_m).toBeCloseTo(3218.688, 3)
    expect(payload?.elevation_gain_m).toBeCloseTo(100, 3)
    expect(payload?.elevation_loss_m).toBeCloseTo(50, 3)
  })

  it('keeps metric distance and elevation inputs on kilometer and meter units', async () => {
    mockUserPrefs.units = 'metric'
    const queryClient = renderManualActivityPage()
    for (const key of ['activities', 'summit-collection', 'settings']) queryClient.setQueryData([key], [])
    const user = userEvent.setup()

    const distanceField = screen.getByText('Distance').closest('div')
    const ascentField = screen.getByText('Ascent').closest('div')
    const descentField = screen.getByText('Descent').closest('div')

    expect(distanceField).not.toBeNull()
    expect(ascentField).not.toBeNull()
    expect(descentField).not.toBeNull()
    expect(within(distanceField!).getByText('km')).toBeInTheDocument()
    expect(within(ascentField!).getByText('m')).toBeInTheDocument()
    expect(within(descentField!).getByText('m')).toBeInTheDocument()

    await user.type(numericField('Distance'), '3.5')
    await user.type(numericField('Ascent'), '120')
    await user.type(numericField('Descent'), '30')
    await user.click(screen.getByRole('button', { name: 'Create activity' }))

    await waitFor(() => expect(createManualActivity).toHaveBeenCalledTimes(1))
    const payload = vi.mocked(createManualActivity).mock.calls[0]?.[0]
    expect(payload?.distance_m).toBeCloseTo(3500, 3)
    expect(payload?.elevation_gain_m).toBeCloseTo(120, 3)
    expect(payload?.elevation_loss_m).toBeCloseTo(30, 3)

    // Lists and numbers that have the new activity are read again.
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/activities/activity-1'))
    const stale = (key: string) => queryClient.getQueryState([key])?.isInvalidated
    expect(['activities', 'summit-collection', 'settings'].map(stale)).toEqual([true, true, false])
  })
})

describe('ManualActivityPage gear', () => {
  beforeEach(async () => {
    mockNavigate.mockReset()
    vi.mocked(createManualActivity).mockClear()
    await i18n.changeLanguage('en')
  })

  it('explains at the gear field why the chosen gear is refused and keeps the form', async () => {
    vi.mocked(fetchGear).mockResolvedValue([{ id: 'gear-1', name: 'Test Bike' } as Gear])
    vi.mocked(createManualActivity).mockRejectedValueOnce(
      new ApiError(409, 'Gear was stored at activity start.', { code: 'workshop_assignment_stored' }),
    )
    renderManualActivityPage()
    const user = userEvent.setup()
    const field = screen.getByRole('combobox', { name: /Gear/ })
    await screen.findByRole('option', { name: 'Test Bike' })
    await user.selectOptions(field, 'gear-1')
    await user.click(screen.getByRole('button', { name: 'Create activity' }))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('“Test Bike” was in storage when this activity started')
    const link = within(alert).getByRole('link', { name: /Open “Test Bike”/ })
    expect(link).toHaveAttribute('href', '/gear/gear-1')
    expect(link).toHaveAttribute('target', '_blank')
    expect(field).toHaveFocus()
    expect(mockNavigate).not.toHaveBeenCalled()

    await user.selectOptions(field, '')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
