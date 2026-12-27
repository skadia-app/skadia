import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import type { RecordingGroup } from '@/api/types'
import type { ValueReviewOpenPart } from '@/api/valueCheck'
import { i18n } from '@/i18n/i18n'
import { recordingLabels } from '@/lib/recordingLabels'
import { invalidateAfterValueDecision } from '@/lib/valueCheckInvalidation'
import { ValueReviewPartsHint } from './ValueReviewPartsHint'

vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient: vi.fn(),
}))

const api = vi.mocked(apiClient)

// Synthetic fixtures.
const ACTIVITY = 'aaaaaaaa-0000-4000-8000-000000000010'
const part = (overrides: Partial<ValueReviewOpenPart>): ValueReviewOpenPart => ({
  activity_id: 'aaaaaaaa-0000-4000-8000-000000000011',
  kind: 'multisport_child',
  display_title: 'Synthetic leg',
  sport_type: 'running',
  sub_type: null,
  started_at: '2026-01-01T08:00:00Z',
  metrics: ['distance'],
  ...overrides,
})

const group = {
  id: 'group-1',
  members: [
    { activity_id: ACTIVITY, recording_device_name: 'Synthetic Watch', source_device: null, source: null },
    {
      activity_id: 'aaaaaaaa-0000-4000-8000-000000000013',
      recording_device_name: 'Synthetic Bike Computer',
      source_device: null,
      source: null,
      original_file_format: 'fit',
    },
  ],
} as unknown as RecordingGroup

function renderHint(
  parts: ValueReviewOpenPart[],
  props: { group?: RecordingGroup; onTab?: (id: string) => void } = {},
) {
  api.mockResolvedValue({ open_parts: parts })
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <ValueReviewPartsHint
          labels={recordingLabels(i18n.t, props.group?.members ?? [])}
          activityId={ACTIVITY}
          recordingGroup={props.group}
          onActiveActivityChange={props.onTab}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { qc, ...view }
}

describe('ValueReviewPartsHint', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })
  afterEach(() => {
    api.mockReset()
  })

  it('renders nothing without open parts', async () => {
    const { container } = renderHint([])
    await waitFor(() => expect(api).toHaveBeenCalledWith(`/activities/${ACTIVITY}/value-check/open-parts`))
    expect(container).toBeEmptyDOMElement()
  })

  it('links each part to its page with its kind and open metrics', async () => {
    renderHint([
      part({ metrics: ['distance', 'elevation'] }),
      part({
        activity_id: 'aaaaaaaa-0000-4000-8000-000000000012',
        kind: 'fusion_source',
        display_title: null,
        sport_type: 'hiking',
        metrics: ['moving_time'],
      }),
    ])
    const hint = await screen.findByTestId('value-review-parts')
    expect(hint).toHaveTextContent('2 parts of this activity have open value checks')
    const leg = screen.getByRole('link', { name: 'Synthetic leg' })
    expect(leg).toHaveAttribute('href', '/activities/aaaaaaaa-0000-4000-8000-000000000011')
    expect(leg.parentElement).toHaveTextContent('Multisport discipline · Distance, Elevation')
    // Without a title the sport names the part.
    const source = screen.getByRole('link', { name: 'Hiking' })
    expect(source).toHaveAttribute('href', '/activities/aaaaaaaa-0000-4000-8000-000000000012')
    expect(source.parentElement).toHaveTextContent('Fusion source · Moving time')
  })

  it('opens another device of the shown group in its tab, named by the device', async () => {
    const onTab = vi.fn()
    renderHint([part({ activity_id: 'aaaaaaaa-0000-4000-8000-000000000013', kind: 'group_secondary' })], {
      group,
      onTab,
    })
    const button = await screen.findByRole('button', { name: 'Synthetic Bike Computer' })
    expect(screen.getByTestId('value-review-parts')).toHaveTextContent(
      '1 part of this activity has an open value check',
    )
    fireEvent.click(button)
    expect(onTab).toHaveBeenCalledWith('aaaaaaaa-0000-4000-8000-000000000013')
  })

  it('uses the same numbered and merged names as the tabs and opens the corresponding recording', async () => {
    const onTab = vi.fn()
    const sibling = group.members[1]
    const members = [
      ...group.members,
      { ...sibling, activity_id: 'aaaaaaaa-0000-4000-8000-000000000014' },
      { ...sibling, activity_id: 'aaaaaaaa-0000-4000-8000-000000000015', is_fused: true },
    ]
    renderHint(
      members.slice(1).map(m => part({ activity_id: m.activity_id.toUpperCase(), kind: 'group_secondary' })),
      { group: { ...group, members }, onTab },
    )
    for (const name of ['Synthetic Bike Computer (2)', 'Synthetic Bike Computer (3)', 'Combined']) {
      fireEvent.click(await screen.findByRole('button', { name }))
    }
    expect(onTab.mock.calls).toEqual(members.slice(1).map(m => [m.activity_id]))
  })

  it('links another device outside the shown group to its page', async () => {
    renderHint([part({ activity_id: 'aaaaaaaa-0000-4000-8000-000000000014', kind: 'group_secondary' })], {
      onTab: vi.fn(),
    })
    expect(await screen.findByRole('link', { name: 'Synthetic leg' })).toHaveAttribute(
      'href',
      '/activities/aaaaaaaa-0000-4000-8000-000000000014',
    )
  })

  it('reads in German', async () => {
    await i18n.changeLanguage('de')
    renderHint([part({ kind: 'group_secondary_child', metrics: ['elevation'] })])
    const hint = await screen.findByTestId('value-review-parts')
    expect(hint).toHaveTextContent('1 Teil dieser Aktivität hat eine offene Wertprüfung')
    expect(hint).toHaveTextContent('Disziplin eines weiteren Geräts · Höhenmeter')
  })

  it('reads the list again after a decision on any activity', async () => {
    const { qc } = renderHint([part({})])
    await screen.findByTestId('value-review-parts')
    api.mockResolvedValue({ open_parts: [] })
    invalidateAfterValueDecision(qc, 'aaaaaaaa-0000-4000-8000-000000000011')
    await waitFor(() => expect(screen.queryByTestId('value-review-parts')).not.toBeInTheDocument())
  })
})
