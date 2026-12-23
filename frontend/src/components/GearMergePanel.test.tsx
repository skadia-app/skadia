import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { fetchGear } from '@/api/gear'
import {
  getDistinctGear,
  getGearDuplicateCandidates,
  mergeGear,
  previewGearMerge,
  setGearDistinct,
  type GearMergePreview,
} from '@/api/gearMerge'
import type { Gear } from '@/api/types'
import type { WorkshopTotals, MergeRecord } from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { resources } from '@/i18n/resources'
import { MERGE_CONFLICT_REASONS } from './gear/merge/DirectMergeDialog'
import GearMergePanel, { type GearMergePanelProps } from './GearMergePanel'

vi.mock('@/api/gearMerge')
vi.mock('@/api/gear', () => ({ fetchGear: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

const gear = (id: string, name: string, activities: number) =>
  ({ id, name, type: 'bike', total_distance_m: 1000, total_activities: activities }) as Gear
const totals = (distance: number, uses: number) =>
  ({
    distance_m: { value: distance, minimum: distance, certainty: 'exact' },
    activity_count: { value: uses, minimum: uses, certainty: 'exact' },
  }) as WorkshopTotals
const record = (id: string, name: string, distance: number, uses: number): MergeRecord => ({
  target: { kind: 'gear', id },
  name,
  typeKey: 'bike',
  totals: totals(distance, uses),
  lastUsedAt: '2026-03-04T10:00:00Z',
})
const preview: GearMergePreview = {
  source: record('copy', 'Road bike (import)', 40_000, 2),
  primary: record('road', 'Road bike', 100_000, 5),
  result: { totals: totals(120_000, 6), lastUsedAt: '2026-03-04T10:00:00Z' },
  sharedActivities: 1,
  moved: { activities: 2, documents: 1, parts: 0 },
  keepsAlias: false,
  conflicts: [],
  revokedDeliveryRules: [],
  digest: 'digest-1',
}

function renderPanel(props: Partial<GearMergePanelProps> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <GearMergePanel onClose={vi.fn()} {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

// The suggestion comes first, the manual choice below has the same action.
const compare = async () => fireEvent.click((await screen.findAllByRole('button', { name: 'Show consequences' }))[0])
const confirmName = 'Merge “Road bike (import)” into “Road bike”'

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.resetAllMocks()
  vi.mocked(getGearDuplicateCandidates).mockResolvedValue([['copy', 'road']])
  vi.mocked(getDistinctGear).mockResolvedValue([])
  vi.mocked(fetchGear).mockResolvedValue([gear('copy', 'Road bike (import)', 2), gear('road', 'Road bike', 5)])
  vi.mocked(previewGearMerge).mockResolvedValue(preview)
  vi.mocked(mergeGear).mockResolvedValue({ status: 'merged', primary_id: 'road', revoked_delivery_rules: [] })
})

describe('GearMergePanel', () => {
  it('shows both records and the outcome before it merges exactly that', async () => {
    renderPanel()
    expect(await screen.findByText('1 possible duplicate found.')).toBeVisible()
    expect(screen.getByRole('radio', { name: /5 activities/ })).toBeChecked()
    await compare()
    const dialog = await screen.findByRole('dialog', { name: confirmName })
    expect(previewGearMerge).toHaveBeenCalledWith('road', 'copy')
    expect(within(dialog).getByRole('columnheader', { name: /^Road bike\s*stays$/ })).toBeVisible()
    expect(within(dialog).getByRole('row', { name: /Distance 40.0 km 100.0 km 120.0 km/ })).toBeVisible()
    expect(within(dialog).getByText(/1 activity is recorded with both and counts once/)).toBeVisible()
    expect(within(dialog).getByText(/2 activities and 1 document$/)).toBeVisible()
    expect(within(dialog).getByText(/“Road bike \(import\)” is deleted/)).toBeVisible()
    expect(mergeGear).not.toHaveBeenCalled()

    fireEvent.click(within(dialog).getByRole('button', { name: confirmName }))
    expect(await screen.findByRole('link', { name: 'Open “Road bike”' })).toHaveAttribute('href', '/gear/road')
    expect(mergeGear).toHaveBeenCalledWith('road', 'copy', 'digest-1')
  })

  it('changes nothing when the comparison is cancelled', async () => {
    renderPanel()
    await compare()
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(mergeGear).not.toHaveBeenCalled()
  })

  it('swaps the direction with the entry that should stay', async () => {
    renderPanel()
    fireEvent.click(await screen.findByRole('radio', { name: /import/ }))
    await compare()
    await waitFor(() => expect(previewGearMerge).toHaveBeenCalledWith('copy', 'road'))
  })

  it('asks again when the items changed after the preview', async () => {
    const json = { code: 'gear_merge_changed' }
    vi.mocked(mergeGear).mockRejectedValueOnce(new ApiError(409, JSON.stringify(json), json))
    renderPanel()
    await compare()
    const confirm = await screen.findByRole('button', { name: confirmName })
    vi.mocked(previewGearMerge).mockResolvedValue({ ...preview, digest: 'digest-2' })
    fireEvent.click(confirm)
    expect(await screen.findByRole('alert')).toHaveTextContent('Something has changed in the meantime.')
    fireEvent.click(await screen.findByRole('button', { name: confirmName }))
    await waitFor(() => expect(mergeGear).toHaveBeenLastCalledWith('road', 'copy', 'digest-2'))
  })

  it('names every reason and rule that blocks a merge', async () => {
    vi.mocked(previewGearMerge).mockResolvedValue({
      ...preview,
      result: undefined,
      digest: undefined,
      conflicts: ['purchase', 'rules'],
      conflictingRules: [{ id: 'rule-1', name: 'Commute' }],
    })
    renderPanel()
    await compare()
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('Both items have different purchase details.')
    expect(alert).toHaveTextContent('Commute')
    expect(within(alert).getByRole('link', { name: 'Open rules' })).toHaveAttribute('href', '/workshop/rules')
    expect(screen.getByRole('button', { name: confirmName })).toBeDisabled()
  })

  it('stores that both stay and lets the user withdraw it', async () => {
    renderPanel()
    vi.mocked(getGearDuplicateCandidates).mockResolvedValue([])
    fireEvent.click(await screen.findByRole('button', { name: 'Keep both' }))
    vi.mocked(getDistinctGear).mockResolvedValue([{ gear_ids: ['copy', 'road'], created_at: '2026-03-04T10:00:00Z' }])
    expect(await screen.findByText('No duplicates found.')).toBeVisible()
    expect(setGearDistinct).toHaveBeenCalledWith('copy', 'road', true)
    fireEvent.click(await screen.findByText('1 pair stays separate'))
    fireEvent.click(screen.getByRole('button', { name: 'Suggest again: Road bike (import) and Road bike' }))
    await waitFor(() => expect(setGearDistinct).toHaveBeenLastCalledWith('copy', 'road', false))
  })

  it('reports a failed search instead of finding nothing', async () => {
    vi.mocked(getGearDuplicateCandidates).mockRejectedValue(new Error('offline'))
    renderPanel()
    expect(await screen.findByRole('alert')).toHaveTextContent('The search for duplicates failed.')
    expect(screen.queryByText('No duplicates found.')).toBeNull()
    vi.mocked(getGearDuplicateCandidates).mockResolvedValue([])
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(await screen.findByText('No duplicates found.')).toBeVisible()
  })

  it('compares parts only as a chosen pair of one type, through the workshop', async () => {
    const merge = vi.fn((_source, _primary, done: () => void) => done())
    const part = (id: string, name: string, typeKey: string) => ({
      target: { kind: 'part', id },
      name,
      typeKey,
      place: 'In storage',
    })
    vi.mocked(getGearDuplicateCandidates).mockResolvedValue([])
    renderPanel({
      workshop: {
        parts: [
          part('c1', 'Chain #1', 'bike.chain'),
          part('c2', 'Chain #2', 'bike.chain'),
          part('t', 'Tyre', 'bike.tire'),
        ],
        merge,
      },
    })
    fireEvent.click(await screen.findByText('Choose two entries yourself'))
    fireEvent.click(await screen.findByRole('radio', { name: 'Parts' }))
    fireEvent.change(screen.getByLabelText('Duplicate entry'), { target: { value: 'c1' } })
    const remaining = screen.getByLabelText('This entry stays')
    expect(within(remaining).queryByRole('option', { name: /Tyre/ })).toBeNull()
    fireEvent.change(remaining, { target: { value: 'c2' } })
    fireEvent.click(screen.getByRole('button', { name: 'Show consequences' }))
    expect(merge).toHaveBeenCalledWith({ kind: 'part', id: 'c1' }, { kind: 'part', id: 'c2' }, expect.any(Function))
    expect(await screen.findByRole('link', { name: 'Open “Chain #2”' })).toHaveAttribute(
      'href',
      '/gear?tab=inventory&component=c2',
    )
    expect(previewGearMerge).not.toHaveBeenCalled()
  })

  it('has a message for every reason in every language', () => {
    for (const [language, catalog] of Object.entries(resources)) {
      const messages = (catalog as { gearPages: { merge: { conflict: Record<string, string> } } }).gearPages.merge
        .conflict
      for (const reason of [...MERGE_CONFLICT_REASONS, 'generic'])
        expect(messages[reason], `${language}: ${reason}`).toBeTruthy()
    }
  })
})
