import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Warning } from '@/api/analytics'
import i18n from 'i18next'
import CorrelationsPanel from './CorrelationsPanel'
import WarningsPanel from './WarningsPanel'

const api = vi.hoisted(() => ({ fetchInsightsCorrelations: vi.fn(), fetchInsightsWarnings: vi.fn() }))
vi.mock('@/api/analytics', () => api)

function show(panel: React.ReactNode) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>{panel}</MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => i18n.changeLanguage('en'))

describe('CorrelationsPanel', () => {
  it('names the pair, its offset and its strength', async () => {
    const pair = { feature_a: 'sleep_score', feature_b: 'hrv_rmssd', n: 40 }
    api.fetchInsightsCorrelations.mockResolvedValue({
      correlations: [{ ...pair, lag_days: 2, r_pearson: -0.62 }],
    })
    show(<CorrelationsPanel />)

    expect(await screen.findByText('HRV, 2 days later')).toBeInTheDocument()
    expect(screen.getByText('Sleep Score')).toBeInTheDocument()
    expect(screen.getByText(/r = −0\.62/)).toHaveTextContent('moderate negative')
    expect(screen.getByText('40 days compared')).toBeInTheDocument()
  })

  it('stays empty when nothing was computed', async () => {
    api.fetchInsightsCorrelations.mockResolvedValue({ correlations: null })
    show(<CorrelationsPanel />)

    expect(await screen.findByText('No correlation data available')).toBeInTheDocument()
  })
})

describe('WarningsPanel', () => {
  const anomaly = (date: string, severity: Warning['severity'] = 'info'): Warning => ({
    type: 'resting_hr_anomaly',
    severity,
    message: 'server text',
    message_params: { date, baseline_mean: 51, baseline_std: 1 },
    value: 66,
    threshold: 53,
    explanation: 'server explanation',
  })

  it('lists the newest five and the rest on request, in the language of the page', async () => {
    api.fetchInsightsWarnings.mockResolvedValue([
      anomaly('2026-05-01', 'danger'),
      ...[2, 3, 4, 5, 6].map(day => anomaly(`2026-05-0${day}`)),
      anomaly('2026-05-06', 'danger'),
    ])
    show(<WarningsPanel />)

    const range = 'The usual range is 49 to 53 bpm.'
    const texts = (await screen.findAllByText(new RegExp(range))).map(e => e.textContent)
    expect(texts).toHaveLength(5)
    expect(texts[0]).toContain('66')
    expect(screen.getAllByText('Critical')).toHaveLength(1)
    expect(screen.queryByText('server text')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Show all 7' }))

    expect(screen.getAllByText(new RegExp(range))).toHaveLength(7)
    expect(screen.queryByRole('button', { name: /Show all/ })).not.toBeInTheDocument()
  })

  it('keeps the usual range within possible values', async () => {
    const params = { date: '2026-05-01', baseline_mean: 97, baseline_std: 2 }
    api.fetchInsightsWarnings.mockResolvedValue([
      { ...anomaly('2026-05-01'), type: 'spo2_anomaly', value: 88, message_params: params },
    ])
    show(<WarningsPanel />)

    expect(await screen.findByText(/88%\. The usual range is 93 to 100%\./)).toBeInTheDocument()
  })
})
