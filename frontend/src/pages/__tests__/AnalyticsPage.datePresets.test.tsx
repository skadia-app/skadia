import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { clearToken, getToken, setToken } from '@/lib/auth'
import { GlobalSportSettingsProvider } from '@/lib/globalSportSettings'
import AnalyticsPage from '../AnalyticsPage'

vi.mock('@/api/stats', () => ({ fetchSportTypeStats: vi.fn(async () => []) }))
vi.mock('@/api/tags', () => ({ fetchTags: vi.fn(async () => []) }))
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn(async () => []) }))
vi.mock('@/hooks/useCapabilities', () => ({ useCapabilities: () => ({ data: undefined }) }))

const existingFrom = '2024-01-01'
const existingTo = '2024-01-31'
const today = '2026-12-28'
const profile = {
  account_today: today,
  date_presets: {
    '30d': { from: '2026-11-29', to: today },
    '90d': { from: '2026-09-30', to: today },
    '6m': { from: '2026-06-29', to: today },
    '1y': { from: '2025-12-29', to: today },
    thisYear: { from: '2026-01-01', to: today },
    ly: { from: '2025-01-01', to: '2025-12-31' },
  },
}

function SearchParams() {
  return <output data-testid="search-params">{useLocation().search}</output>
}

function openFilters() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <GlobalSportSettingsProvider>
        <MemoryRouter initialEntries={[`/analytics/training?from=${existingFrom}&to=${existingTo}&sport_type=cycling`]}>
          <AnalyticsPage />
          <SearchParams />
        </MemoryRouter>
      </GlobalSportSettingsProvider>
    </QueryClientProvider>,
  )
  fireEvent.click(screen.getByRole('button', { name: /^Filter/ }))
}

function pickPreset(name: string) {
  fireEvent.click(screen.getByRole('button', { name }))
}

function expectRange(from: string | null, to: string | null) {
  const params = new URLSearchParams(screen.getByTestId('search-params').textContent)
  expect(params.get('from')).toBe(from)
  expect(params.get('to')).toBe(to)
  expect(params.get('sport_type')).toBe('cycling')
}

function delayedResponse() {
  let resolve!: (response: Response) => void
  const response = new Promise<Response>(done => {
    resolve = done
  })
  return { response, resolve }
}

function sessionToken(subject: string, issued: number) {
  return `header.${btoa(JSON.stringify({ sub: subject, iat: issued }))}.signature`
}

afterEach(() => {
  clearToken()
  vi.restoreAllMocks()
})

describe('Analytics date presets', () => {
  it('fetches the profile afresh on each click and uses the selected server pair', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => Response.json(profile))
    openFilters()

    for (const [label, preset] of [
      ['30 Tage', '30d'],
      ['90 Tage', '90d'],
      ['6 Monate', '6m'],
      ['1 Jahr', '1y'],
    ] as const) {
      pickPreset(label)
      const { from, to } = profile.date_presets[preset]
      await waitFor(() => expectRange(from, to))
    }

    // The filter stays open across a change of account day.
    const nextDay = '2026-12-29'
    fetch.mockResolvedValueOnce(
      Response.json({ account_today: nextDay, date_presets: { '30d': { from: '2026-11-30', to: nextDay } } }),
    )
    pickPreset('30 Tage')
    await waitFor(() => expectRange('2026-11-30', nextDay))

    expect(fetch).toHaveBeenCalledTimes(5)
    for (const [url, options] of fetch.mock.calls) {
      expect(url).toBe('/api/v1/me')
      expect(options?.method ?? 'GET').toBe('GET')
      expect(options?.cache).toBe('no-store')
    }
  })

  it.each([
    ['missing account day', { date_presets: profile.date_presets }],
    ['invalid account day', { ...profile, account_today: '2026-02-29' }],
    ['missing pair', { account_today: today, date_presets: {} }],
    ['invalid start', { account_today: today, date_presets: { '30d': { from: '2026-11-31', to: today } } }],
    ['reversed range', { account_today: today, date_presets: { '30d': { from: '2026-12-29', to: today } } }],
    [
      'end different from account day',
      { account_today: today, date_presets: { '30d': { from: existingFrom, to: existingTo } } },
    ],
  ])('keeps the previous filter for a profile with %s', async (_case, body) => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json(body))
    openFilters()

    pickPreset('30 Tage')

    await screen.findByRole('alert')
    expectRange(existingFrom, existingTo)
  })

  it('keeps the session and lets manual dates and All work after a profile read failure', async () => {
    const token = sessionToken('account', 1)
    setToken(token)
    const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json({}, { status: 500 }))
    openFilters()

    pickPreset('30 Tage')
    await screen.findByRole('alert')
    expectRange(existingFrom, existingTo)
    expect(getToken()).toBe(token)

    fireEvent.change(screen.getByLabelText('Von'), { target: { value: '2024-01-02' } })
    expectRange('2024-01-02', existingTo)
    expect(screen.queryByRole('alert')).toBeNull()
    pickPreset('Alles')
    expectRange(null, null)
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('refreshes an expired session and uses the retried profile', async () => {
    setToken(sessionToken('account', 1))
    const renewedToken = sessionToken('account', 2)
    const fetch = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(new Response(null, { status: 401 }))
      .mockResolvedValueOnce(Response.json({ token: renewedToken }))
      .mockResolvedValueOnce(Response.json(profile))
    openFilters()

    pickPreset('30 Tage')

    await waitFor(() => expectRange(profile.date_presets['30d'].from, today))
    expect(fetch.mock.calls.map(([url]) => url)).toEqual(['/api/v1/me', '/api/v1/auth/refresh', '/api/v1/me'])
    expect(getToken()).toBe(renewedToken)
  })

  it('ignores a delayed response after a newer preset', async () => {
    const first = delayedResponse()
    const fetch = vi
      .spyOn(globalThis, 'fetch')
      .mockReturnValueOnce(first.response)
      .mockResolvedValueOnce(Response.json(profile))
    openFilters()

    pickPreset('30 Tage')
    pickPreset('90 Tage')
    await waitFor(() => expectRange(profile.date_presets['90d'].from, today))

    await act(async () => first.resolve(Response.json(profile)))
    expect(fetch.mock.calls[0][1]?.signal?.aborted).toBe(true)
    expectRange(profile.date_presets['90d'].from, today)
  })

  it.each([
    [
      'manual dates',
      '2024-01-02',
      existingTo,
      () => {
        fireEvent.change(screen.getByLabelText('Von'), { target: { value: '2024-01-02' } })
      },
    ],
    ['All', null, null, () => pickPreset('Alles')],
  ] as const)('ignores a delayed response after choosing %s', async (_case, from, to, select) => {
    const pending = delayedResponse()
    vi.spyOn(globalThis, 'fetch').mockReturnValueOnce(pending.response)
    openFilters()

    pickPreset('30 Tage')
    select()
    await act(async () => pending.resolve(Response.json(profile)))

    expectRange(from, to)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('ignores a response whose body finishes after an account switch', async () => {
    setToken(sessionToken('account-a', 1))
    const pendingBody = delayedResponse()
    const response = Response.json(null)
    const readBody = vi.spyOn(response, 'json').mockImplementation(async () => (await pendingBody.response).json())
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(response)
    openFilters()

    pickPreset('30 Tage')
    await waitFor(() => expect(readBody).toHaveBeenCalled())
    setToken(sessionToken('account-b', 1))
    await act(async () => pendingBody.resolve(Response.json(profile)))

    expectRange(existingFrom, existingTo)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('discards the pending preset when navigating to another analytics tab', async () => {
    const pending = delayedResponse()
    const fetch = vi.spyOn(globalThis, 'fetch').mockReturnValueOnce(pending.response)
    openFilters()

    pickPreset('30 Tage')
    fireEvent.click(screen.getByRole('link', { name: 'Statistiken' }))
    await act(async () => pending.resolve(Response.json(profile)))

    expect(fetch.mock.calls[0][1]?.signal?.aborted).toBe(true)
    expect(screen.getByTestId('search-params').textContent).toBe('')
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
