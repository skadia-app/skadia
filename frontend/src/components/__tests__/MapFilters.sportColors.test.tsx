import { useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchSportTypeStats } from '@/api/stats'
import { i18n } from '@/i18n/i18n'
import { useMapFilters } from '@/pages/map/useMapFilters'
import { SportSettingsSection } from '@/pages/settings/SportSettingsSection'
import MapFilters from '../MapFilters'

const { setSportColors, resetAllColors } = vi.hoisted(() => ({ setSportColors: vi.fn(), resetAllColors: vi.fn() }))
vi.mock('@/lib/globalSportSettings', () => ({
  useGlobalSportSettings: () => ({
    getSportColor: (sport: string) => (sport === 'running' ? '#123456' : '#654321'),
    setSportColors,
    resetAllColors,
    customColors: { running: '#123456', walking: '#654321' },
    hideUnused: true,
  }),
}))
vi.mock('@/components/TagFilterInput', () => ({ default: () => null }))
vi.mock('@/components/GearFilterInput', () => ({ default: () => null }))
vi.mock('@/api/stats', () => ({ fetchSportTypeStats: vi.fn() }))

function statistics(keys: string[]) {
  return keys.map(key => {
    const [sport_type, sub_type] = key.split(':')
    return { sport_type, sub_type, count: 1 }
  })
}

function renderEditor(selection: string[] | null, existing: string[] | null, settings = false) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity, retry: false } } })
  if (existing) client.setQueryData(['sport-type-stats'], statistics(existing))
  const preview = vi.fn()
  function MapPanel() {
    const { filters, handleFilterChange } = useMapFilters()
    const [colors, setColors] = useState<Record<string, string> | null>(null)
    return (
      <MapFilters
        filters={{
          ...filters,
          sportTypes: selection && new Set(selection),
          colorConfig: { ...filters.colorConfig, mode: 'per-type' },
        }}
        onChange={handleFilterChange}
        previewColors={colors}
        onColorPreview={next => {
          preview(next)
          setColors(next)
        }}
      />
    )
  }
  render(
    <QueryClientProvider client={client}>{settings ? <SportSettingsSection /> : <MapPanel />}</QueryClientProvider>,
  )
  return { client, preview }
}

async function startPreview(swatch: HTMLElement) {
  const user = userEvent.setup()
  await user.click(swatch)
  const input = screen.getByPlaceholderText('#RRGGBB')
  await user.clear(input)
  await user.type(input, '#abcdef')
  return user
}

beforeEach(() => vi.clearAllMocks())

describe('sport color editors', () => {
  it.each([false, true])(
    'protects hidden exceptions until statistics load and after failure (settings %s)',
    async settings => {
      let reject!: (err: Error) => void
      vi.mocked(fetchSportTypeStats).mockReturnValueOnce(
        new Promise((_, fail) => {
          reject = fail
        }),
      )
      renderEditor(null, null, settings)
      if (settings) fireEvent.click(screen.getByText(i18n.t('settingsPage.sports.title')))
      const expectLocked = () => {
        expect(screen.queryByTitle('#123456')).toBeNull()
        expect(screen.queryByTitle('#888888')).toBeNull()
        expect(screen.queryByRole('button', { name: i18n.t('map.filters.reset') })).toBeNull()
        expect(screen.queryByRole('button', { name: i18n.t('settingsPage.sports.resetAll') })).toBeNull()
      }
      expectLocked()
      reject(new Error('offline'))
      await screen.findByText(i18n.t('settingsPage.sports.statsFailed'))
      expectLocked()
    },
  )

  it('previews, saves and resets exactly the active, used sports once per base sport', async () => {
    const { preview } = renderEditor(
      ['running', 'running:trail', 'hiking'],
      ['running', 'running:trail', 'walking', 'cycling'],
    )
    const user = await startPreview(screen.getByTitle('#123456'))
    expect(preview).toHaveBeenLastCalledWith({ running: '#ABCDEF' })
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(setSportColors).toHaveBeenCalledExactlyOnceWith(['running'], '#ABCDEF', undefined)
    expect(preview).toHaveBeenLastCalledWith(null)
    await user.click(screen.getByRole('button', { name: i18n.t('map.filters.reset') }))
    expect(setSportColors).toHaveBeenLastCalledWith(['running'], null)
  })

  it.each([
    { selection: [], existing: ['running'] },
    { selection: null, existing: [] },
    { selection: ['running'], existing: ['cycling'] },
  ])('offers no color reset when the intersection is empty (%j)', ({ selection, existing }) => {
    renderEditor(selection, existing)
    expect(screen.queryByRole('button', { name: i18n.t('map.filters.reset') })).toBeNull()
  })

  it.each([{ selection: null }, { selection: ['running', 'walking', 'running:trail'] }])(
    'saves and resets a fully selected category independently of other map filters (%j)',
    async ({ selection }) => {
      renderEditor(selection, ['running', 'running:trail', 'walking', 'cycling'])
      const user = await startPreview(screen.getByTitle('#888888'))
      await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
      expect(setSportColors).toHaveBeenCalledExactlyOnceWith(['running', 'walking'], '#ABCDEF', 'run')
      await user.click(screen.getByRole('button', { name: i18n.t('map.filters.reset') }))
      expect(setSportColors).toHaveBeenLastCalledWith(
        selection
          ? ['running', 'walking', 'category:run']
          : ['running', 'walking', 'category:run', 'cycling', 'category:bike'],
        null,
      )
    },
  )

  it('does not turn a swimming group into a color for all water sports', async () => {
    renderEditor(null, ['swimming'])
    const user = await startPreview(screen.getByTitle('#654321'))
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(setSportColors).toHaveBeenCalledExactlyOnceWith(['swimming'], '#ABCDEF', undefined)
  })

  it('keeps mixed sport choices intact when a hex color is incomplete', async () => {
    renderEditor(null, ['running', 'walking'])
    const user = userEvent.setup()
    await user.click(screen.getByTitle('#888888'))
    const input = screen.getByPlaceholderText('#RRGGBB')
    expect(screen.getByRole('button', { name: i18n.t('common.save') })).toBeDisabled()
    await user.type(input, '#abcd{Enter}')
    expect(setSportColors).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(setSportColors).not.toHaveBeenCalled()
    expect(input).toHaveValue('#abcd')
    await user.type(input, 'ef{Enter}')
    expect(setSportColors).toHaveBeenCalledTimes(1)
    expect(setSportColors.mock.calls[0][1]).toBe('#ABCDEF')
  })

  it('discards the preview when the filter section collapses without an outside mouse event', async () => {
    const { preview } = renderEditor(null, ['running'])
    const user = await startPreview(screen.getByTitle('#123456'))
    const header = screen.getByRole('button', { name: i18n.t('map.filters.title') })
    header.focus()
    await user.keyboard('{Enter}')
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(preview).toHaveBeenLastCalledWith(null)
    expect(setSportColors).not.toHaveBeenCalled()
  })

  it('cancels a group edit when refreshed statistics change the group membership', async () => {
    const { client, preview } = renderEditor(null, ['running', 'walking'])
    await startPreview(screen.getByTitle('#888888'))
    client.setQueriesData({ queryKey: ['sport-type-stats'] }, statistics(['running']))
    await waitFor(() => expect(preview).toHaveBeenLastCalledWith(null))
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(setSportColors).not.toHaveBeenCalled()
  })

  it('saves a settings category even when only one member has activities', async () => {
    renderEditor(null, ['running:trail'], true)
    fireEvent.click(screen.getByText(i18n.t('settingsPage.sports.title')))
    const user = await startPreview(screen.getAllByTitle('#123456')[0])
    expect(screen.getAllByTitle('#ABCDEF')).toHaveLength(2)
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(setSportColors).toHaveBeenCalledExactlyOnceWith(['running'], '#ABCDEF', 'run')
    await user.click(screen.getByRole('button', { name: i18n.t('settingsPage.sports.resetAll') }))
    expect(resetAllColors).toHaveBeenCalledOnce()
  })
})
