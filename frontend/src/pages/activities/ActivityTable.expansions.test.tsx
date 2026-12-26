import { act, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Activity } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { ActivityTable } from './ActivityTable'
import { useActivityExpansions } from './useActivityExpansions'
import { useActivitySelection } from './useActivitySelection'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

const fetchMock = vi.fn<typeof fetch>()

const parent: Activity = {
  id: 'parent-1',
  user_id: 'user-1',
  title: 'Synthetic multisport activity',
  sport_type: 'multisport',
  sub_type: null,
  started_at: '2026-01-01T10:00:00Z',
  elapsed_time_s: 1200,
  distance_m: 3000,
  elevation_gain_m: null,
  elevation_loss_m: null,
  has_gps: false,
  is_electric: false,
  is_commute: false,
  is_indoor: false,
  is_virtual: false,
  exclude_from_heatmap: false,
  exclude_from_stats: false,
  tags: [],
  visibility: 'private',
  enrichment_status: 'pending',
  needs_classification: false,
  created_at: '2026-01-01T10:00:00Z',
  updated_at: '2026-01-01T10:00:00Z',
}
const child: Activity = {
  ...parent,
  id: 'child-1',
  parent_id: parent.id,
  sport_type: 'running',
  title: 'Synthetic run',
}

function Table() {
  const expansions = useActivityExpansions()
  const selection = useActivitySelection()
  return (
    <ActivityTable
      activities={[parent]}
      sortBy={null}
      sortIndicator={() => ''}
      toggleSort={() => {}}
      selection={selection}
      jumpDate=""
      recentlySavedId={null}
      lastActivityId={null}
      expansions={expansions}
      onVisitActivity={() => {}}
      onOpenMenu={() => {}}
      onQuickEdit={() => {}}
      onConflictClick={() => {}}
    />
  )
}

function toggleDisciplines() {
  fireEvent.click(screen.getByTitle(i18n.t('activities.row.showDisciplines')))
}

describe('activity discipline rows', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    fetchMock.mockReset()
    vi.stubGlobal('fetch', fetchMock)
    fetchMock.mockResolvedValue(new Response(JSON.stringify({ children: [] })))
  })

  afterEach(() => vi.unstubAllGlobals())

  it.each(['http', 'network'] as const)(
    'shows a generic %s error in the expanded row and can recover on reopening',
    async failure => {
      if (failure === 'http') fetchMock.mockResolvedValueOnce(new Response('', { status: 500 }))
      else fetchMock.mockRejectedValueOnce(new Error('Network unavailable'))
      render(
        <MemoryRouter>
          <Table />
        </MemoryRouter>,
      )

      toggleDisciplines()
      expect(await screen.findByRole('alert')).toHaveTextContent('The disciplines could not be loaded.')
      expect(screen.getByText('Synthetic multisport activity')).toBeInTheDocument()

      fetchMock.mockImplementation(async () => new Response(JSON.stringify({ children: [child] })))
      toggleDisciplines()
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
      toggleDisciplines()
      expect(await screen.findByText('Synthetic run')).toBeInTheDocument()
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    },
  )

  it('exposes whether the disciplines are expanded to assistive technology', async () => {
    render(
      <MemoryRouter>
        <Table />
      </MemoryRouter>,
    )
    const toggle = screen.getByTitle(i18n.t('activities.row.showDisciplines'))
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    await act(async () => fireEvent.click(toggle))
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
  })

  it('keeps one pending discipline request when a row is quickly collapsed and reopened', async () => {
    let finish: (response: Response) => void = () => {}
    fetchMock.mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finish = resolve
        }),
    )
    render(
      <MemoryRouter>
        <Table />
      </MemoryRouter>,
    )

    toggleDisciplines()
    toggleDisciplines()
    toggleDisciplines()
    expect(fetchMock).toHaveBeenCalledTimes(1)

    await act(async () => {
      finish(new Response(JSON.stringify({ children: [child] })))
    })
    expect(screen.getByText('Synthetic run')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('does not label a successful empty result as an error or refetch it on reopening', async () => {
    render(
      <MemoryRouter>
        <Table />
      </MemoryRouter>,
    )
    await act(async () => toggleDisciplines())
    expect(fetchMock).toHaveBeenCalledTimes(1)
    toggleDisciplines()
    toggleDisciplines()
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
