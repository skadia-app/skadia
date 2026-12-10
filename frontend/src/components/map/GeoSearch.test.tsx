import '@testing-library/jest-dom'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import GeoSearch from './GeoSearch'
import { apiFetch } from '@/lib/auth'

vi.mock('@/lib/auth', () => ({
  apiFetch: vi.fn(),
}))

const mockedApiFetch = vi.mocked(apiFetch)

describe('GeoSearch', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    mockedApiFetch.mockResolvedValue(
      new Response(
        JSON.stringify({
          results: [
            {
              name: 'Synthetic Place',
              type: 'settlement',
              lat: 1.2,
              lng: 3.4,
              source: 'local',
            },
          ],
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    )
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('searches through the backend endpoint and flies to the selected result', async () => {
    const flyTo = vi.fn()
    const mapRef = { current: { flyTo } } as any
    render(<GeoSearch mapRef={mapRef} embedded />)

    fireEvent.change(screen.getByPlaceholderText('Ort suchen...'), {
      target: { value: 'Syn' },
    })
    await act(async () => {
      vi.advanceTimersByTime(500)
      await Promise.resolve()
    })

    expect(mockedApiFetch).toHaveBeenCalledTimes(1)
    const [url] = mockedApiFetch.mock.calls[0]
    expect(url).toContain('/api/v1/geo/search?')
    expect(url).toContain('q=Syn')
    expect(url).toContain('sources=local')
    expect(url).not.toContain('external=1')
    expect(url).not.toMatch(/^https?:\/\//)

    vi.useRealTimers()
    await waitFor(() => expect(screen.getByText('Synthetic Place')).toBeInTheDocument())
    fireEvent.click(await screen.findByText('Synthetic Place'))

    expect(flyTo).toHaveBeenCalledWith({
      center: [3.4, 1.2],
      zoom: 14,
      duration: 1500,
    })
  })

  it('U4: hints at the online search for addresses, with a link only where allowed', async () => {
    mockedApiFetch.mockImplementation(
      async () =>
        new Response(
          JSON.stringify({ results: [], online: { enabled: false, suggested: false }, address_detected: true }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        ),
    )
    const mapRef = { current: { flyTo: vi.fn() } } as any
    for (const settingsLink of [true, false]) {
      const { unmount } = render(
        <MemoryRouter>
          <GeoSearch mapRef={mapRef} embedded settingsLink={settingsLink} />
        </MemoryRouter>,
      )
      fireEvent.change(screen.getByPlaceholderText('Ort suchen...'), { target: { value: 'Example Street 4' } })
      await act(async () => {
        vi.advanceTimersByTime(500)
        for (let i = 0; i < 5; i++) await Promise.resolve()
      })
      // Shown in the list and announced through the live region.
      expect(screen.getAllByText(/Hausnummern und Postleitzahlen/)).toHaveLength(2)
      if (settingsLink) {
        expect(screen.getByRole('link', { name: 'Einstellungen' })).toHaveAttribute('href', '/settings?tab=karte')
      } else {
        expect(screen.queryByRole('link')).not.toBeInTheDocument()
      }
      unmount()
    }
  })

  it('U3: starts the online search from the list with the arrow keys and Enter', async () => {
    const bodies = [
      { results: [], online: { enabled: true, suggested: false }, address_detected: false },
      {
        results: [{ name: 'Synthetic Online', type: 'place', lat: 1, lng: 2, source: 'external' }],
        external_status: 'available',
      },
    ]
    mockedApiFetch.mockImplementation(
      async () =>
        new Response(JSON.stringify(bodies.shift()), { status: 200, headers: { 'Content-Type': 'application/json' } }),
    )
    const mapRef = { current: { flyTo: vi.fn() } } as any
    render(<GeoSearch mapRef={mapRef} embedded />)
    const input = screen.getByPlaceholderText('Ort suchen...')
    fireEvent.change(input, { target: { value: 'Synthetic' } })
    await act(async () => {
      vi.advanceTimersByTime(500)
      for (let i = 0; i < 5; i++) await Promise.resolve()
    })
    const row = screen.getByRole('option', { name: 'Online weitersuchen' })
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    expect(input).toHaveAttribute('aria-activedescendant', row.id)
    fireEvent.keyDown(input, { key: 'Enter' })
    await act(async () => {
      for (let i = 0; i < 5; i++) await Promise.resolve()
    })
    expect(mockedApiFetch).toHaveBeenCalledTimes(2)
    expect(mockedApiFetch.mock.calls[1][0]).toContain('type=external')
    expect(screen.getByRole('option', { name: /Synthetic Online/ })).toBeInTheDocument()
    expect(input).not.toHaveAttribute('aria-activedescendant')
    // A further Enter without a selection does nothing.
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(mapRef.current.flyTo).not.toHaveBeenCalled()
  })
})
