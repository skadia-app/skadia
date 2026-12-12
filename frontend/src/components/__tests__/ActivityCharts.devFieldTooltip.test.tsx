import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { StreamPoint } from '@/api/types'
import { CHART_TAB } from '@/components/activity/ChartTabs'
import { i18n } from '@/i18n/i18n'
import { expectMarkupNameAsText, MARKUP_NAME } from '@/test/markupText'

const state = vi.hoisted(() => ({ factories: [] as Array<() => any> }))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

vi.mock('@/api/activities', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/activities')>()),
  fetchDeveloperFields: vi.fn(() =>
    Promise.resolve([{ field_key: 'dev_power_1', field_name: MARKUP_NAME, units: 'Watts' }]),
  ),
}))

vi.mock('@/hooks/useECharts', () => ({
  useECharts: (factory: () => any) => {
    state.factories.push(factory)
    return { current: null }
  },
}))

import ActivityCharts from '../ActivityCharts'

function streams(): StreamPoint[] {
  return [0, 1, 2].map(i => ({
    time: `2026-05-31T08:0${i}:00Z`,
    distance_m: i * 100,
    developer_fields: { dev_power_1: 200 + i },
  })) as StreamPoint[]
}

describe('ActivityCharts developer field tooltip text', () => {
  it('shows a developer field name from the recording with markup as text', async () => {
    await i18n.changeLanguage('en')
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <ActivityCharts
          streams={streams()}
          onHover={() => {}}
          activityId="activity-1"
          activeTab={CHART_TAB.developerFields}
        />
      </QueryClientProvider>,
    )

    const devOption = () =>
      state.factories
        .map(build => build())
        .find(option => option?.series?.some?.((s: { name?: string }) => s.name === MARKUP_NAME))
    await waitFor(() => expect(devOption()).toBeDefined())

    expectMarkupNameAsText(devOption().tooltip.formatter([{ dataIndex: 1 }]))
  })
})
