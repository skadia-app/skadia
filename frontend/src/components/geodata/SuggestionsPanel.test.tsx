import '@testing-library/jest-dom/vitest'
import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { GeoSuggestion } from '@/api/geodata'
import SuggestionsPanel, { rectangleAround } from './SuggestionsPanel'

const mocks = vi.hoisted(() => ({ suggestions: vi.fn() }))

vi.mock('@/api/geodata', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/geodata')>()),
  fetchGeodataSuggestions: mocks.suggestions,
}))

/** Rows field for field as `GET /admin/geodata/suggestions` writes them (synthetic regions). */
const OWN_ONLY: GeoSuggestion = {
  region_id: 'region-c',
  label: 'Region C',
  iso: [],
  own_activities: 12,
  other_users: 0,
  own_bbox: { min_lon: 84.1, min_lat: 27.6, max_lon: 85.4, max_lat: 28.3 },
  area_id: null,
}
const OTHERS_ONLY: GeoSuggestion = {
  region_id: 'region-b',
  label: 'Region B',
  iso: [],
  own_activities: 0,
  other_users: 4,
  own_bbox: null,
  area_id: null,
}
const WITH_AREA: GeoSuggestion = {
  region_id: 'region-d',
  label: 'Region D',
  iso: [],
  own_activities: 1,
  other_users: 3,
  own_bbox: { min_lon: 20, min_lat: 40, max_lon: 20, max_lat: 40 },
  area_id: 'region-d',
}

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>
}

function renderPanel(canAdd = true) {
  const handlers = { onAddCountry: vi.fn(), onAddRectangle: vi.fn(), onEditArea: vi.fn() }
  render(<SuggestionsPanel canAdd={canAdd} maxSqDeg={4} {...handlers} />, { wrapper })
  return handlers
}

function item(name: string) {
  return screen.getByText(name).closest('li') as HTMLElement
}

describe('rectangleAround', () => {
  it('adds the margin and rounds outward', () => {
    expect(rectangleAround({ min_lon: 10.0004, min_lat: 46.2, max_lon: 10.5, max_lat: 46.6 }, 25)).toEqual({
      bbox: { min_lon: 9.8, min_lat: 46, max_lon: 10.7, max_lat: 46.8 },
      clamped: false,
    })
  })

  it('makes a rectangle around a single start point', () => {
    expect(rectangleAround({ min_lon: 20, min_lat: 40, max_lon: 20, max_lat: 40 }, 25)).toEqual({
      bbox: { min_lon: 19.8, min_lat: 39.8, max_lon: 20.2, max_lat: 40.2 },
      clamped: false,
    })
  })

  it('shrinks a spread-out extent to the largest area around its centre', () => {
    const r = rectangleAround({ min_lon: 0, min_lat: 40, max_lon: 10, max_lat: 44 }, 4)
    expect(r?.clamped).toBe(true)
    const b = r?.bbox
    expect(b && (b.max_lon - b.min_lon) * (b.max_lat - b.min_lat)).toBeLessThanOrEqual(4)
    expect(b && (b.min_lon + b.max_lon) / 2).toBeCloseTo(5, 1)
  })

  it('cuts the margin at the edge of the coordinate range without calling it shrunk', () => {
    expect(rectangleAround({ min_lon: 179.5, min_lat: 84.5, max_lon: 179.9, max_lat: 84.9 }, 25)).toEqual({
      bbox: { min_lon: 179.3, min_lat: 84.3, max_lon: 180, max_lat: 85 },
      clamped: false,
    })
  })
})

describe('SuggestionsPanel', () => {
  beforeEach(() => {
    mocks.suggestions.mockReset()
    mocks.suggestions.mockResolvedValue([OWN_ONLY, OTHERS_ONLY, WITH_AREA])
  })

  it('opens by itself with the suggestions and their counts', async () => {
    renderPanel()
    const header = screen.getByRole('button', { name: /Vorschläge aus Aktivitäten/ })
    expect(await screen.findByText('Region C')).toBeInTheDocument()
    expect(header).toHaveAttribute('aria-expanded', 'true')
    expect(header).toHaveTextContent('(3)')
    expect(within(item('Region C')).getByText('12 eigene Aktivitäten')).toBeInTheDocument()
    expect(within(item('Region B')).getByText('Aktivitäten von 4 anderen Nutzern')).toBeInTheDocument()
    expect(
      within(item('Region D')).getByText('1 eigene Aktivität · Aktivitäten von 3 anderen Nutzern'),
    ).toBeInTheDocument()
  })

  it('adds a country and offers a rectangle only around the own activities', async () => {
    const h = renderPanel()
    await screen.findByText('Region C')
    expect(within(item('Region B')).queryByRole('button', { name: /Ausschnitt um meine Aktivitäten/ })).toBeNull()

    await userEvent.click(within(item('Region B')).getByRole('button', { name: 'Region B: Land hinzufügen' }))
    expect(h.onAddCountry).toHaveBeenCalledWith(OTHERS_ONLY)

    await userEvent.click(
      within(item('Region C')).getByRole('button', { name: 'Region C: Ausschnitt um meine Aktivitäten' }),
    )
    expect(h.onAddRectangle).toHaveBeenCalledWith(
      OWN_ONLY,
      { min_lon: 83.9, min_lat: 27.4, max_lon: 85.6, max_lat: 28.5 },
      false,
    )
  })

  it('offers to change an existing area without map data instead of adding the country', async () => {
    const h = renderPanel()
    await screen.findByText('Region D')
    const row = item('Region D')
    expect(within(row).getByText('Als Gebiet ohne Kartendaten vorhanden.')).toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /Land hinzufügen/ })).toBeNull()
    await userEvent.click(within(row).getByRole('button', { name: 'Region D: Funktionen ändern' }))
    expect(h.onEditArea).toHaveBeenCalledWith('region-d')
  })

  it('opens by itself on a general load failure', async () => {
    mocks.suggestions.mockRejectedValueOnce(new Error('offline'))
    renderPanel()
    expect(await screen.findByRole('alert')).toHaveTextContent('Die Vorschläge konnten nicht geladen werden.')
  })

  it('blocks the actions while areas cannot be added', async () => {
    renderPanel(false)
    await screen.findByText('Region C')
    for (const button of within(item('Region C')).getAllByRole('button')) expect(button).toBeDisabled()
  })

  it('stays closed without suggestions and says so when opened', async () => {
    mocks.suggestions.mockResolvedValue([])
    renderPanel()
    const header = screen.getByRole('button', { name: /Vorschläge aus Aktivitäten/ })
    await waitFor(() => expect(mocks.suggestions).toHaveBeenCalled())
    expect(header).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(header)
    expect(await screen.findByText('Alle Aktivitäten beginnen in Gebieten mit Kartendaten.')).toBeInTheDocument()
  })

  it('explains a computation that took too long and tries again on request', async () => {
    mocks.suggestions.mockRejectedValueOnce(
      new ApiError(503, 'Service Unavailable', { error: 'suggestions_timeout', message: 'too long' }),
    )
    renderPanel()
    // The section opens by itself: a closed one would hide the failure.
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Die Berechnung der Vorschläge hat zu lange gedauert. Versuche es in ein paar Minuten erneut.',
    )
    expect(screen.getByRole('button', { name: /Vorschläge aus Aktivitäten/ })).toHaveAttribute('aria-expanded', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(await screen.findByText('Region C')).toBeInTheDocument()
    expect(mocks.suggestions).toHaveBeenCalledTimes(2)
  })
})
