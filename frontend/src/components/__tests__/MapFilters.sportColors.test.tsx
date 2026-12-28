import { useState } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchSportTypeStats } from '@/api/stats'
import { i18n } from '@/i18n/i18n'
import { useMapFilters } from '@/pages/map/useMapFilters'
import { SportSettingsSection } from '@/pages/settings/SportSettingsSection'
import MapFilters from '../MapFilters'

const { saveColors, resetAllColors, customColors } = vi.hoisted(() => ({
  saveColors: vi.fn(),
  resetAllColors: vi.fn(),
  customColors: {} as Record<string, string>,
}))
vi.mock('@/lib/globalSportSettings', () => ({
  useGlobalSportSettings: () => ({
    saveColors,
    resetAllColors,
    customColors,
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
    const [colors, setColors] = useState<Record<string, string | null> | null>(null)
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

beforeEach(() => {
  vi.clearAllMocks()
  for (const key of Object.keys(customColors)) delete customColors[key]
  Object.assign(customColors, { running: '#123456', walking: '#654321', swimming: '#654321', cycling: '#654321' })
})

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
    const patch = { running: '#ABCDEF', 'running:trail': null }
    expect(preview).toHaveBeenLastCalledWith(patch)
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).toHaveBeenCalledExactlyOnceWith(patch)
    expect(preview).toHaveBeenLastCalledWith(null)
    await user.click(screen.getByRole('button', { name: i18n.t('map.filters.reset') }))
    expect(saveColors).toHaveBeenLastCalledWith({ running: null, 'running:trail': null })
  })

  it.each([
    { selection: [], existing: ['running'] },
    { selection: null, existing: [] },
    { selection: ['running'], existing: ['cycling'] },
  ])('offers no color reset when the intersection is empty (%j)', ({ selection, existing }) => {
    renderEditor(selection, existing)
    expect(screen.queryByRole('button', { name: i18n.t('map.filters.reset') })).toBeNull()
  })

  it('colors one subtype without touching its sport or its siblings', async () => {
    const { preview } = renderEditor(null, ['cycling', 'cycling:road', 'cycling:mountain'])
    const user = userEvent.setup()
    await user.click(
      screen.getByRole('button', { name: i18n.t('map.filters.expandColorGroup', { name: 'Radfahrten' }) }),
    )
    const row = screen.getByText('Rennrad').parentElement!
    await startPreview(within(row).getByTitle('#654321'))
    expect(preview).toHaveBeenLastCalledWith({ 'cycling:road': '#ABCDEF' })
    expect(screen.getAllByTitle('#ABCDEF')).toHaveLength(1)
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).toHaveBeenCalledExactlyOnceWith({ 'cycling:road': '#ABCDEF' })
  })

  it.each([{ selection: null }, { selection: ['running', 'walking', 'running:trail'] }])(
    'saves and resets a fully selected category independently of other map filters (%j)',
    async ({ selection }) => {
      renderEditor(selection, ['running', 'running:trail', 'walking', 'cycling'])
      const user = await startPreview(screen.getByTitle('#888888'))
      await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
      const cleared = { running: null, 'running:trail': null, walking: null }
      expect(saveColors).toHaveBeenCalledExactlyOnceWith({ ...cleared, 'category:run': '#ABCDEF' })
      await user.click(screen.getByRole('button', { name: i18n.t('map.filters.reset') }))
      const reset = { ...cleared, 'category:run': null }
      expect(saveColors).toHaveBeenLastCalledWith(
        selection ? reset : { ...reset, cycling: null, 'category:bike': null },
      )
    },
  )

  it('does not turn a swimming group into a color for all water sports', async () => {
    renderEditor(null, ['swimming'])
    const user = await startPreview(screen.getByTitle('#654321'))
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).toHaveBeenCalledExactlyOnceWith({ swimming: '#ABCDEF' })
  })

  it('keeps mixed sport choices intact when a hex color is incomplete', async () => {
    renderEditor(null, ['running', 'walking'])
    const user = userEvent.setup()
    await user.click(screen.getByTitle('#888888'))
    const input = screen.getByPlaceholderText('#RRGGBB')
    expect(screen.getByRole('button', { name: i18n.t('common.save') })).toBeDisabled()
    await user.type(input, '#abcd{Enter}')
    expect(saveColors).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).not.toHaveBeenCalled()
    expect(input).toHaveValue('#abcd')
    await user.type(input, 'ef{Enter}')
    expect(saveColors).toHaveBeenCalledExactlyOnceWith({ running: null, walking: null, 'category:run': '#ABCDEF' })
  })

  it('discards the preview when the filter section collapses without an outside mouse event', async () => {
    const { preview } = renderEditor(null, ['running'])
    const user = await startPreview(screen.getByTitle('#123456'))
    const header = screen.getByRole('button', { name: i18n.t('map.filters.title') })
    header.focus()
    await user.keyboard('{Enter}')
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(preview).toHaveBeenLastCalledWith(null)
    expect(saveColors).not.toHaveBeenCalled()
  })

  it('cancels a group edit when refreshed statistics change the group membership', async () => {
    const { client, preview } = renderEditor(null, ['running', 'walking'])
    await startPreview(screen.getByTitle('#888888'))
    client.setQueriesData({ queryKey: ['sport-type-stats'] }, statistics(['running']))
    await waitFor(() => expect(preview).toHaveBeenLastCalledWith(null))
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(saveColors).not.toHaveBeenCalled()
  })

  it('cancels a group edit when refreshed statistics change which sports it covers', async () => {
    const { client, preview } = renderEditor(['swimming:lap_swimming'], ['swimming:lap_swimming'])
    await startPreview(screen.getByTitle('#654321'))
    client.setQueriesData(
      { queryKey: ['sport-type-stats'] },
      statistics(['swimming:lap_swimming', 'swimming:open_water']),
    )
    await waitFor(() => expect(preview).toHaveBeenLastCalledWith(null))
    expect(screen.queryByPlaceholderText('#RRGGBB')).toBeNull()
    expect(saveColors).not.toHaveBeenCalled()
  })

  it('saves a settings category even when only one member has activities', async () => {
    renderEditor(null, ['running:trail'], true)
    fireEvent.click(screen.getByText(i18n.t('settingsPage.sports.title')))
    const user = await startPreview(screen.getAllByTitle('#123456')[0])
    expect(screen.getAllByTitle('#ABCDEF')).toHaveLength(2)
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).toHaveBeenCalledExactlyOnceWith({
      running: null,
      'running:trail': null,
      'category:run': '#ABCDEF',
    })
    await user.click(screen.getByRole('button', { name: i18n.t('settingsPage.sports.resetAll') }))
    expect(resetAllColors).toHaveBeenCalledOnce()
  })

  it('lists the used subtypes of a sport in the settings and colors one of them', async () => {
    renderEditor(null, ['cycling', 'cycling:road'], true)
    fireEvent.click(screen.getByText(i18n.t('settingsPage.sports.title')))
    expect(screen.queryByText('Rennrad')).toBeNull()
    const user = userEvent.setup()
    await user.click(
      screen.getByRole('button', { name: i18n.t('map.filters.expandColorGroup', { name: 'Radfahren' }) }),
    )
    expect(screen.queryByText('MTB')).toBeNull()
    await startPreview(within(screen.getByText('Rennrad').parentElement!).getByTitle('#654321'))
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).toHaveBeenCalledExactlyOnceWith({ 'cycling:road': '#ABCDEF' })
  })

  it.each([
    {
      name: 'only a subtype of a sport',
      selection: ['cycling:road'],
      existing: ['cycling', 'cycling:road', 'cycling:mountain'],
      saved: { 'cycling:road': '#ABCDEF' },
      reset: { 'cycling:road': null },
    },
    {
      name: 'some of the used subtypes',
      selection: ['swimming:lap_swimming'],
      existing: ['swimming:lap_swimming', 'swimming:open_water'],
      saved: { 'swimming:lap_swimming': '#ABCDEF' },
      reset: { 'swimming:lap_swimming': null },
    },
    {
      name: 'every used subtype of a sport',
      selection: null,
      existing: ['swimming:lap_swimming'],
      saved: { swimming: '#ABCDEF', 'swimming:lap_swimming': null },
      reset: { swimming: null, 'swimming:lap_swimming': null },
    },
  ])('keeps the hidden entries of a sport when a group shows $name', async ({ selection, existing, saved, reset }) => {
    renderEditor(selection, existing)
    const user = await startPreview(screen.getByTitle('#654321'))
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    expect(saveColors).toHaveBeenCalledExactlyOnceWith(saved)
    await user.click(screen.getByRole('button', { name: i18n.t('map.filters.reset') }))
    expect(saveColors).toHaveBeenLastCalledWith(reset)
  })

  it('marks the settings rows that a category color previews', async () => {
    renderEditor(null, ['running', 'walking'], true)
    fireEvent.click(screen.getByText(i18n.t('settingsPage.sports.title')))
    await startPreview(screen.getByTitle('#888888'))
    expect(screen.getAllByText(i18n.t('settingsPage.sports.previewSuffix'))).toHaveLength(2)
    expect(screen.queryByRole('button', { name: i18n.t('settingsPage.sports.reset') })).toBeNull()
  })

  it('keeps an unused subtype with a color of its own listed so that it can be reset', async () => {
    customColors['cycling:mountain'] = '#00FF00'
    renderEditor(null, ['cycling', 'cycling:road'], true)
    fireEvent.click(screen.getByText(i18n.t('settingsPage.sports.title')))
    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: i18n.t('map.filters.expandColorGroup', { name: 'Radfahren' }) }))
    expect(screen.getByText('MTB')).toBeInTheDocument()
  })
})

it('offers mouse coordinates in Terra Incognita and keeps the choice on filter reset', () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onChange = vi.fn()
  function MapPanel() {
    const { filters } = useMapFilters()
    const [enabled, setEnabled] = useState(false)
    return (
      <MapFilters
        filters={{ ...filters, opacity: 55 }}
        onChange={onChange}
        previewColors={null}
        onColorPreview={vi.fn()}
        viewMode="terra_incognita"
        mouseCoordinates={{ enabled, setEnabled }}
      />
    )
  }
  render(
    <QueryClientProvider client={client}>
      <MapPanel />
    </QueryClientProvider>,
  )
  const toggle = screen.getByRole('switch', { name: i18n.t('map.locationMenu.mouseCoordinates') })
  fireEvent.click(toggle)
  expect(toggle.getAttribute('aria-checked')).toBe('true')
  fireEvent.click(screen.getByRole('button', { name: i18n.t('map.filters.resetFilters') }))
  expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ opacity: 70 }))
  expect(toggle.getAttribute('aria-checked')).toBe('true')
})
