import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchMapLayers, fetchUserMapLayers, type MapLayer, type UserMapLayer } from '@/api/mapLayers'
import { getHeatmapSettings, updateHeatmapSettings } from '@/api/settings'
import { i18n } from '@/i18n/i18n'
import { loadDefaultBaseStyle, saveDefaultBaseStyle } from '@/lib/mapDefaults'

const capabilities = vi.hoisted(() => ({ value: {} as Record<string, boolean> }))
const stored = vi.hoisted(() => ({
  sampling_interval_m: 75,
  teleport_threshold_m: 5000,
  teleport_filter_map: false,
  teleport_filter_activity: true,
}))

vi.mock('@/api/mapLayers', () => ({ fetchMapLayers: vi.fn(), fetchUserMapLayers: vi.fn() }))
vi.mock('@/api/settings', () => ({
  getHeatmapSettings: vi.fn(async () => stored),
  updateHeatmapSettings: vi.fn(async settings => settings),
}))
vi.mock('@/hooks/useCapabilities', () => ({
  useCapabilities: () => ({ data: capabilities.value, isLoading: false }),
}))
vi.mock('@/lib/useEnrichmentSettings', () => ({
  useEnrichmentSettings: () => ({ settings: undefined, mutation: { mutate: vi.fn(), isPending: false } }),
}))
const prefs = vi.hoisted(() => ({ locale: 'de', units: 'metric' }))
vi.mock('@/providers/UserProvider', () => ({
  ANONYMOUS_USER_ID: 'anon',
  useCurrentUserId: () => 'user-1',
  useUser: () => prefs,
}))

import { HeatmapSettingsSection } from './HeatmapSettingsSection'

const instanceMap = {
  id: 5,
  key: 'instance',
  role: 'base',
  name: 'Instance',
  source_kind: 'raster_tiles',
  scope: 'instance',
  is_system: true,
  enabled: true,
  sort_order: 1,
} as MapLayer
const ownMap = {
  id: 5,
  role: 'base',
  name: 'Own',
  source_kind: 'raster_tiles',
  enabled: true,
  sort_order: 1,
} as UserMapLayer

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const section = () => (
    <QueryClientProvider client={client}>
      <HeatmapSettingsSection />
    </QueryClientProvider>
  )
  const view = render(section())
  return { client, select: screen.getByRole<HTMLSelectElement>('combobox'), rerender: () => view.rerender(section()) }
}
const replaced = () =>
  screen.queryByRole('option', { name: i18n.t('settingsPage.map.defaultStyleReplaced', { name: 'Instance' }) })
const notLoaded = () => screen.queryByRole('option', { name: i18n.t('settingsPage.map.defaultStyleNotLoaded') })

describe('default base map setting', () => {
  beforeEach(() => {
    localStorage.clear()
    capabilities.value = {}
    vi.mocked(fetchMapLayers)
      .mockReset()
      .mockResolvedValue({ layers: [instanceMap], system_visibility: {} })
    vi.mocked(fetchUserMapLayers).mockReset().mockResolvedValue([ownMap])
  })

  it('offers own base maps, marked as such, and stores the choice', async () => {
    saveDefaultBaseStyle('instance')
    const { select } = renderSection()
    await screen.findByRole('option', { name: i18n.t('map.ownMapAria', { name: 'Own' }) })
    fireEvent.change(select, { target: { value: 'user-base-5' } })
    expect(loadDefaultBaseStyle()).toBe('user-base-5')
    expect(select.value).toBe('user-base-5')
  })

  it('keeps an own default while own maps load', async () => {
    saveDefaultBaseStyle('user-base-5')
    let finish!: (layers: UserMapLayer[]) => void
    vi.mocked(fetchUserMapLayers).mockReturnValue(
      new Promise(resolve => {
        finish = resolve
      }),
    )
    const { select } = renderSection()
    await screen.findByRole('option', { name: 'Instance' })
    expect(loadDefaultBaseStyle()).toBe('user-base-5')
    expect(notLoaded()).not.toBeNull()
    expect(select.value).toBe('user-base-5')

    finish([ownMap])
    await waitFor(() => expect(notLoaded()).toBeNull())
    expect(select.value).toBe('user-base-5')
  })

  it('keeps an own default after own maps failed to load', async () => {
    saveDefaultBaseStyle('user-base-5')
    vi.mocked(fetchUserMapLayers).mockRejectedValue(new Error('unavailable'))
    const { client, select } = renderSection()
    await screen.findByRole('option', { name: 'Instance' })
    await waitFor(() => expect(client.getQueryState(['user-map-layers', 'user-1'])?.status).toBe('error'))
    expect(loadDefaultBaseStyle()).toBe('user-base-5')
    expect(select.value).toBe('user-base-5')
  })

  it('keeps the default when the instance maps failed to load', async () => {
    saveDefaultBaseStyle('instance')
    vi.mocked(fetchMapLayers).mockRejectedValue(new Error('unavailable'))
    renderSection()
    await screen.findByRole('option', { name: i18n.t('map.ownMapAria', { name: 'Own' }) })
    expect(loadDefaultBaseStyle()).toBe('instance')
  })

  it.each(['user-base-99', 'removed'])('names the map used for a default that is not available (%s)', async key => {
    saveDefaultBaseStyle(key)
    const { select } = renderSection()
    await waitFor(() => expect(replaced()).not.toBeNull())
    expect(notLoaded()).toBeNull()
    expect(select.value).toBe(key)
    expect(loadDefaultBaseStyle()).toBe(key)

    // The map in use can be made the default.
    fireEvent.change(select, { target: { value: 'instance' } })
    expect(loadDefaultBaseStyle()).toBe('instance')
    expect(replaced()).toBeNull()
  })

  it('names the fallback for a capability-blocked default without replacing the saved choice', async () => {
    capabilities.value = { offline_map: false }
    const limited = {
      ...instanceMap,
      id: 8,
      key: 'limited',
      name: 'Limited map',
      requires_capability: 'offline_map',
    } as MapLayer
    vi.mocked(fetchMapLayers).mockResolvedValue({ layers: [instanceMap, limited], system_visibility: {} })
    saveDefaultBaseStyle('limited')
    const { select, rerender } = renderSection()

    await waitFor(() =>
      expect(screen.getByRole('status').textContent).toBe(
        i18n.t('settingsPage.map.defaultStyleReplaced', { name: 'Instance' }),
      ),
    )
    const blocked = screen.getByRole<HTMLOptionElement>('option', {
      name: i18n.t('settingsPage.map.missingCapability', { name: 'Limited map', capability: 'offline_map' }),
    })
    expect(blocked.disabled).toBe(true)
    expect(select.value).toBe('limited')
    expect(loadDefaultBaseStyle()).toBe('limited')

    capabilities.value = { offline_map: true }
    rerender()
    await waitFor(() => expect(screen.queryByRole('status')).toBeNull())
    expect(select.value).toBe('limited')
    expect(loadDefaultBaseStyle()).toBe('limited')
  })

  it('returns to an own default that was switched off for a while', async () => {
    saveDefaultBaseStyle('user-base-5')
    vi.mocked(fetchUserMapLayers).mockResolvedValue([{ ...ownMap, enabled: false }])
    const { client, select } = renderSection()
    await waitFor(() => expect(replaced()).not.toBeNull())

    client.setQueryData(['user-map-layers', 'user-1'], [ownMap])
    await waitFor(() => expect(replaced()).toBeNull())
    expect(select.value).toBe('user-base-5')
  })

  it('groups the maps by category as soon as two are used', async () => {
    const photo = { ...instanceMap, id: 6, key: 'photo', name: 'Photo', category: 'aerial' } as MapLayer
    const limited = { ...photo, id: 7, key: 'limited', name: 'Limited', requires_capability: 'offline_map' }
    capabilities.value = { offline_map: false }
    vi.mocked(fetchMapLayers).mockResolvedValue({ layers: [instanceMap, limited, photo], system_visibility: {} })
    const { select } = renderSection()
    await screen.findByRole('option', { name: 'Photo' })
    await screen.findByRole('option', { name: i18n.t('map.ownMapAria', { name: 'Own' }) })
    const groups = [...select.querySelectorAll('optgroup')].map(({ label, children }) => [
      label,
      [...children].map(option => (option as HTMLOptionElement).value),
    ])
    expect(groups).toEqual([
      [i18n.t('mapLayers.categories.other'), ['instance', 'user-base-5']],
      [i18n.t('mapLayers.categories.aerial'), ['photo', 'limited']],
    ])
  })
})

describe('heatmap and track settings', () => {
  const mapTracks = () =>
    screen.queryByRole<HTMLInputElement>('checkbox', { name: i18n.t('settingsPage.map.mapTracks') })

  beforeEach(() => {
    prefs.units = 'metric'
    vi.mocked(fetchMapLayers).mockReset().mockResolvedValue({ layers: [], system_visibility: {} })
    vi.mocked(fetchUserMapLayers).mockReset().mockResolvedValue([])
  })

  it('explains the fixed map limit in the selected units even with the filter off', async () => {
    const { rerender } = renderSection()
    await waitFor(() => expect(mapTracks()).toHaveAccessibleDescription(/2 km/))
    prefs.units = 'imperial'
    rerender()
    expect(mapTracks()).toHaveAccessibleDescription(/1,2 mi/)
  })

  it('offers no values to save until the stored ones are known', async () => {
    vi.mocked(getHeatmapSettings).mockRejectedValueOnce(new Error('unavailable'))
    renderSection()
    expect(mapTracks()).toBeNull()
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain(i18n.t('settingsPage.analysis.loadFailed'))
    expect(mapTracks()).toBeNull()
    expect(screen.queryByText(i18n.t('settingsPage.map.samplingInterval'))).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    await waitFor(() => expect(mapTracks()?.checked).toBe(false))
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByText('75 m')).not.toBeNull()
  })

  it('saves a change together with the other stored values', async () => {
    renderSection()
    await waitFor(() => expect(mapTracks()).not.toBeNull())
    fireEvent.click(mapTracks()!)
    fireEvent.click(screen.getByRole('button', { name: i18n.t('settingsPage.save') }))
    await waitFor(() => expect(updateHeatmapSettings).toHaveBeenCalled())
    expect(vi.mocked(updateHeatmapSettings).mock.calls[0][0]).toEqual({ ...stored, teleport_filter_map: true })
    // The next change starts from what was saved, without loading it again.
    await waitFor(() => expect(screen.queryByRole('button', { name: i18n.t('settingsPage.save') })).toBeNull())
    expect(mapTracks()?.checked).toBe(true)
  })
})
