import { act, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchAllProfiles, type RoutingProfileEntry } from '@/api/routingProfiles'
import { ROUTING_PROFILES_QUERY_KEY } from '@/components/route-planner/usePlannerProfileChoices'
import { createPlannerFixture, useRoutePlanner } from '@/hooks/__tests__/useRoutePlanner.test-support'
import { CAPABILITIES_QUERY_KEY } from '@/hooks/useCapabilities'
import { updateMeasurementAccount } from '@/lib/measurementSession'
import { writeStoredProfile } from '@/hooks/routePlanner/profileNames'
import { RulerControls } from './RulerControls'
import { readMeasurement, writeMeasurement } from './storage'
import type { WayProfile } from './types'
import { useRulerEditor } from './useRulerEditor'
import { useWayChoices, WayPicker } from './WayPicker'

vi.mock('@/api/routingProfiles', () => ({ fetchAllProfiles: vi.fn() }))
vi.mock('@/providers/UserProvider', async importOriginal => ({
  ...(await importOriginal<typeof import('@/providers/UserProvider')>()),
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

const namedProfile: RoutingProfileEntry = {
  id: 'named',
  engine: 'brouter',
  name: 'local-walk',
  source: 'filesystem',
  base_profile: 'local-walk',
  config: null,
  sport_types: [],
  editable: false,
}

const savedConfig = { profile: 'hiking', uphill_cost: 3, allow_steps: false, predicates: [{ sport: 'hiking' }] }
const savedProfile: RoutingProfileEntry = {
  id: 'saved',
  engine: 'badrouter',
  name: 'Quiet hills',
  source: 'user',
  base_profile: 'hiking',
  config: savedConfig,
  sport_types: ['hiking'],
  editable: true,
}

describe('ruler profile choices', () => {
  const { wrapper, reset } = createPlannerFixture()

  beforeEach(async () => {
    await reset()
    vi.mocked(fetchAllProfiles).mockResolvedValue({ profiles: [namedProfile, savedProfile] })
  })

  it('waits for capability discovery before declaring a restored profile unavailable', () => {
    const chosen: WayProfile = { engine: 'brouter', name: 'local-walk' }
    const { result, rerender } = renderHook(
      (pending: boolean) =>
        useWayChoices({ ...useRoutePlanner(), capabilities: null, capabilitiesPending: pending }, false, chosen),
      { wrapper, initialProps: true },
    )
    expect(result.current.pickerProps).toMatchObject({ available: false, pending: true })
    rerender(false)
    expect(result.current.pickerProps).toMatchObject({ available: false, pending: false })
  })

  it('snapshots active planner overrides and uses fresh planner defaults when inactive', async () => {
    const { result, rerender } = renderHook(
      (active: boolean) => {
        const planner = useRoutePlanner()
        return { planner, ...useWayChoices(planner, active, null) }
      },
      { wrapper, initialProps: true },
    )
    expect(result.current.initial).toBeNull()
    await waitFor(() => expect(result.current.available).toBe(true))

    await act(async () => result.current.planner.profile.setAndRecalculate(savedConfig))
    const snapshot = result.current.initial
    expect(snapshot).toEqual({ engine: 'badrouter', config: savedConfig })
    expect(snapshot?.engine === 'badrouter' && snapshot.config.predicates).not.toBe(savedConfig.predicates)

    await act(async () => result.current.planner.profile.setAndRecalculate({ profile: 'mtb' }))
    expect(snapshot).toEqual({ engine: 'badrouter', config: savedConfig })
    expect(result.current.initial).toEqual({ engine: 'badrouter', config: { profile: 'mtb' } })

    writeStoredProfile('road')
    rerender(false)
    expect(result.current.initial).toEqual({ engine: 'badrouter', config: { profile: 'road' } })
  })

  it.each(['empty', 'failed'])('offers all six planner fallbacks when the named catalog is %s', async state => {
    const client = await reset()
    client.setQueryData(CAPABILITIES_QUERY_KEY, { badrouter: false, brouter: true })
    if (state === 'empty') vi.mocked(fetchAllProfiles).mockResolvedValue({ profiles: [] })
    else vi.mocked(fetchAllProfiles).mockRejectedValue(new Error('Catalog unavailable'))

    const { result } = renderHook(() => useWayChoices(useRoutePlanner(), false, null), { wrapper })

    await waitFor(() => expect(result.current.available).toBe(true))
    expect(result.current.initial).toEqual({ engine: 'brouter', name: 'hiking-mountain' })
    expect(result.current.pickerProps.choices.map(choice => choice.profile)).toEqual(
      ['hiking-mountain', 'fastbike', 'mtb', 'gravel', 'trekking', 'shortest'].map(name => ({
        engine: 'brouter',
        name,
      })),
    )
  })

  it('keeps a saved named profile pending until the catalog settles', async () => {
    const client = await reset()
    client.setQueryData(CAPABILITIES_QUERY_KEY, { badrouter: true, brouter: true })
    vi.mocked(fetchAllProfiles).mockImplementation(() => new Promise(() => {}))
    const chosen = { engine: 'brouter', name: namedProfile.name } as const
    const { result } = renderHook(() => useWayChoices(useRoutePlanner(), false, chosen), { wrapper })

    expect(result.current.available).toBe(false)
    expect(result.current.pickerProps).toMatchObject({ selected: chosen, pending: true })
    const picker = render(<WayPicker {...result.current.pickerProps} onChange={vi.fn()} />)
    const select = screen.getByRole<HTMLSelectElement>('combobox')
    expect(select.selectedOptions[0]).toHaveTextContent(namedProfile.name)
    expect(select.selectedOptions[0]).not.toHaveTextContent('nicht verfügbar')

    act(() => client.setQueryData(ROUTING_PROFILES_QUERY_KEY, { profiles: [] }))
    await waitFor(() => expect(result.current.pickerProps.pending).toBe(false))
    expect(result.current.available).toBe(false)
    expect(result.current.pickerProps.selected).toEqual(chosen)
    picker.rerender(<WayPicker {...result.current.pickerProps} onChange={vi.fn()} />)
    expect(select.selectedOptions[0]).toHaveTextContent('nicht verfügbar')
  })

  it.each([false, true])('blocks the saved profile in air mode with other routing available: %s', async brouter => {
    const client = await reset()
    client.setQueryData(CAPABILITIES_QUERY_KEY, { badrouter: false, brouter })
    const owner = 'example'
    const profile = { engine: 'badrouter', config: savedConfig } as const
    const points = [{ lat: 0, lng: 1 }]
    updateMeasurementAccount(owner, false)
    try {
      expect(writeMeasurement(owner, { points, profile, closed: false, mode: 'ways', elevation: false })).toBe(true)

      function Controls() {
        const editor = useRulerEditor(owner, false)
        const choices = useWayChoices(useRoutePlanner(), false, editor.value.profile)
        return <RulerControls editor={editor} choices={choices} legs={[]} crosshair={false} target={null} />
      }
      const controls = render(<Controls />, { wrapper })
      fireEvent.click(screen.getByRole('button', { name: 'Luftlinie' }))

      const ways = screen.getByRole('button', { name: 'Entlang von Wegen' })
      expect(ways).toBeDisabled()
      expect(readMeasurement(owner)).toMatchObject({ mode: 'air', profile, points })

      if (brouter) {
        const replacement = await screen.findByRole<HTMLOptionElement>('option', { name: /local-walk/ })
        const select = screen.getByRole<HTMLSelectElement>('combobox', { name: 'Profil' })
        expect(select.selectedOptions[0]).toHaveTextContent('nicht verfügbar')
        fireEvent.change(select, { target: { value: replacement.value } })
        expect(ways).toBeEnabled()
        expect(readMeasurement(owner)).toMatchObject({
          mode: 'ways',
          profile: { engine: 'brouter', name: namedProfile.name },
          points,
        })
      } else {
        expect(screen.getByText('Wegeberechnung ist nicht verfügbar.')).toBeVisible()
      }
      controls.unmount()
    } finally {
      updateMeasurementAccount(null, true)
    }
  })

  it('keeps an unavailable named profile selected and offers a custom replacement as a copy', async () => {
    const client = await reset()
    const { result } = renderHook(
      (chosen: WayProfile) => {
        const planner = useRoutePlanner()
        return useWayChoices(planner, false, chosen)
      },
      { wrapper, initialProps: { engine: 'brouter', name: namedProfile.name } },
    )
    await waitFor(() => expect(result.current.available).toBe(true))

    act(() => client.setQueryData(ROUTING_PROFILES_QUERY_KEY, { profiles: [savedProfile] }))
    await waitFor(() => expect(result.current.available).toBe(false))
    expect(result.current.initial).toEqual({ engine: 'badrouter', config: { profile: 'hiking' } })

    const onChange = vi.fn<(profile: WayProfile) => void>()
    render(<WayPicker {...result.current.pickerProps} onChange={onChange} />)
    const select = screen.getByRole('combobox')
    expect((select as HTMLSelectElement).selectedOptions[0].textContent).toContain(namedProfile.name)

    const replacement = screen.getByRole('option', { name: /Quiet hills/ }) as HTMLOptionElement
    fireEvent.change(select, { target: { value: replacement.value } })
    const picked = onChange.mock.calls[0][0]
    expect(picked).toEqual({ engine: 'badrouter', config: savedConfig })
    expect(picked.engine === 'badrouter' && picked.config.predicates).not.toBe(savedConfig.predicates)
  })
})
