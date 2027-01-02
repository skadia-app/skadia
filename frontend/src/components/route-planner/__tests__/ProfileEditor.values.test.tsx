import '@testing-library/jest-dom/vitest'
import { readFileSync } from 'node:fs'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getProfileDefaults, type ProfileDefaultsResponse } from '@/api/routes'
import { FIELD_METADATA, SNAP_DISTANCE_LIMITS, WAY_COST_LIMITS, type ProfileConfig } from '@/lib/routingProfiles'
import ProfileEditor from '../ProfileEditor'

vi.mock('@/api/routes', () => ({ getProfileDefaults: vi.fn() }))

const UPHILL = 'Aufstiegskosten'

const WAY_COSTS = [
  'path_cost',
  'track_cost',
  'track_grade1_cost',
  'track_grade2_cost',
  'track_grade3_cost',
  'track_grade4_cost',
  'track_grade5_cost',
  'footway_cost',
  'cycleway_cost',
  'bridleway_cost',
  'pedestrian_cost',
  'residential_cost',
  'service_cost',
  'unclassified_cost',
  'tertiary_cost',
  'secondary_cost',
  'primary_cost',
]

const defaults = {
  profile: 'hiking',
  uphill_cost: 5,
  turn_cost: 20,
  ...Object.fromEntries(WAY_COSTS.map(key => [key, 2])),
} as ProfileDefaultsResponse

/** The editor with a parent that keeps the profile, as the planner does. */
function renderEditor(initial: ProfileConfig = { profile: 'hiking' }) {
  const onChange = vi.fn()
  let setConfig!: (config: ProfileConfig) => void
  function Parent() {
    const [config, set] = useState(initial)
    setConfig = set
    return (
      <ProfileEditor
        config={config}
        onChange={next => {
          onChange(next)
          set(next)
        }}
      />
    )
  }
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Parent />
    </QueryClientProvider>,
  )
  return { onChange, setConfig: (config: ProfileConfig) => setConfig(config) }
}

/** The slider and the number of a field in an opened section. */
async function field(section: RegExp, label: string) {
  const name = await screen.findByText(label).catch(() => {
    fireEvent.click(screen.getByRole('button', { name: section }))
    return screen.findByText(label)
  })
  const row = name.closest<HTMLElement>('.space-y-1')!
  return {
    slider: within(row).getByRole('slider') as HTMLInputElement,
    number: () => within(row).getByTitle('Klicken zum Bearbeiten'),
    row,
  }
}

describe('ProfileEditor values', () => {
  beforeEach(() => {
    vi.mocked(getProfileDefaults).mockReset()
    vi.mocked(getProfileDefaults).mockResolvedValue(defaults)
  })

  it('uses the bounds exercised by the API validation tests', () => {
    // The API test asserts each exact field name and range at both boundaries.
    const source = readFileSync('../services/api/internal/routing/profile_validate_bounds_test.go', 'utf8')
    const ranges = source.matchAll(/"(\w+) %[^"]+ out of range \[([\d.]+), ([\d.]+)\]"/g)
    const bounds = Object.fromEntries(
      Array.from(ranges, ([, key, min, max]) => [key, { min: Number(min), max: Number(max) }]),
    )
    for (const field of FIELD_METADATA) {
      // The API accepts any trail visibility value.
      if (field.type === 'boolean' || field.key === 'max_trail_visibility' || field.key === 'trail_visibility_penalty')
        continue
      expect(bounds[field.key], field.key).toEqual({ min: field.min, max: field.max })
    }
    for (const key of WAY_COSTS) expect(bounds[key], key).toEqual(WAY_COST_LIMITS)
    expect(bounds.snap_threshold_m).toEqual(SNAP_DISTANCE_LIMITS)
  })

  it('selects a profile once and shows its defaults when they arrive', async () => {
    let arrive!: () => void
    vi.mocked(getProfileDefaults).mockImplementation(profile =>
      profile === 'mtb'
        ? new Promise(resolve => {
            arrive = () => resolve({ ...defaults, profile: 'mtb', uphill_cost: 9 })
          })
        : Promise.resolve(defaults),
    )
    const { onChange } = renderEditor()
    expect((await field(/Höhe/, UPHILL)).slider).toHaveValue('5')

    fireEvent.click(screen.getByRole('button', { name: 'MTB' }))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'mtb' })
    expect(await screen.findByText('Lade Profil-Defaults...')).toBeInTheDocument()

    arrive()
    expect((await field(/Höhe/, UPHILL)).slider).toHaveValue('9')
    expect(onChange).toHaveBeenCalledTimes(1)
  })

  it('inherits the MTB trail preference and keeps an explicit zero only on MTB', async () => {
    vi.mocked(getProfileDefaults).mockResolvedValue({ ...defaults, profile: 'mtb', path_preference: 15 })
    const { onChange, setConfig } = renderEditor({ profile: 'mtb' })
    const { slider } = await field(/Wegtypen/, 'Trailvorliebe')
    expect(slider).toHaveValue('15')
    expect(slider).toHaveAttribute('min', '0')
    expect(slider).toHaveAttribute('max', '30')
    expect(slider).toHaveAttribute('step', '0.5')
    fireEvent.change(slider, { target: { value: '0' } })
    fireEvent.pointerUp(slider)
    expect(onChange).toHaveBeenLastCalledWith({ profile: 'mtb', path_preference: 0 })
    expect(slider).toHaveValue('0')

    vi.mocked(getProfileDefaults).mockResolvedValue({ ...defaults, profile: 'gravel' })
    act(() => setConfig({ profile: 'gravel', path_preference: 7 }))
    await screen.findByText('Radrouten-Boost')
    expect(screen.queryByText('Trailvorliebe')).not.toBeInTheDocument()
  })

  it('switches ferries off for every profile and drops the value at its default', async () => {
    for (const profile of ['hiking', 'road']) {
      vi.mocked(getProfileDefaults).mockResolvedValue({ ...defaults, profile, allow_ferries: true })
      const { onChange } = renderEditor({ profile })
      await screen.findByText('Fähren erlaubt').catch(() => {
        fireEvent.click(screen.getByRole('button', { name: /Schwierigkeit/ }))
      })
      const toggle = await screen.findByRole('switch', { name: 'Fähren erlaubt' })
      expect(toggle).toBeChecked()
      fireEvent.click(toggle)
      expect(onChange).toHaveBeenLastCalledWith({ profile, allow_ferries: false })
      // The name and the note switch as well, each click once.
      fireEvent.click(screen.getByText(/deutlichen Umweg sparen/))
      expect(onChange).toHaveBeenLastCalledWith({ profile })
      expect(onChange).toHaveBeenCalledTimes(2)
      cleanup()
    }
  })

  it('offers to load missing defaults again', async () => {
    vi.mocked(getProfileDefaults).mockRejectedValueOnce(new Error('offline'))
    renderEditor()
    fireEvent.click(await screen.findByRole('button', { name: 'Erneut versuchen' }))
    expect((await field(/Höhe/, UPHILL)).slider).toHaveValue('5')
  })

  it.each([
    ['value', /Höhe/, UPHILL, 'uphill_cost', '12', '30'],
    ['way cost', /Wegekosten/, 'Pfad', 'path_cost', '4', '7'],
  ] as const)('reports a dragged %s once it is let go', async (_, section, label, key, first, last) => {
    const { onChange } = renderEditor()
    const { slider, row } = await field(section, label)
    fireEvent.change(slider, { target: { value: first } })
    fireEvent.change(slider, { target: { value: last } })
    fireEvent.keyUp(slider, { key: 'Control' })
    expect(row).toHaveTextContent(last)
    expect(onChange).not.toHaveBeenCalled()

    fireEvent.pointerUp(slider)
    fireEvent.blur(slider)
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'hiking', [key]: Number(last) })
  })

  it.each(['pointerCancel', 'blur'] as const)('reports a dragged value on %s', async event => {
    const { onChange } = renderEditor()
    const { slider } = await field(/Höhe/, UPHILL)
    fireEvent.change(slider, { target: { value: '30' } })
    fireEvent[event](slider)
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'hiking', uphill_cost: 30 })
  })

  it('reports a held arrow key once', async () => {
    const { onChange } = renderEditor()
    const { slider } = await field(/Höhe/, UPHILL)
    for (const value of ['6', '7', '8']) {
      fireEvent.keyDown(slider, { key: 'ArrowRight' })
      fireEvent.change(slider, { target: { value } })
    }
    fireEvent.keyUp(slider, { key: 'ArrowRight' })
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'hiking', uphill_cost: 8 })
  })

  it('reports nothing for a slider that returns to its value', async () => {
    const { onChange } = renderEditor()
    const { slider } = await field(/Höhe/, UPHILL)
    fireEvent.change(slider, { target: { value: '30' } })
    fireEvent.change(slider, { target: { value: '5' } })
    fireEvent.pointerUp(slider)
    expect(onChange).not.toHaveBeenCalled()
  })

  it('drops the position of a slider when the value changes elsewhere', async () => {
    const { onChange, setConfig } = renderEditor()
    const { slider } = await field(/Höhe/, UPHILL)
    fireEvent.change(slider, { target: { value: '30' } })
    act(() => setConfig({ profile: 'hiking', uphill_cost: 11 }))
    expect(slider).toHaveValue('11')
    fireEvent.pointerUp(slider)
    expect(onChange).not.toHaveBeenCalled()
  })

  it.each([
    [/Höhe/, UPHILL, 'uphill_cost', 200],
    [/Wegekosten/, 'Pfad', 'path_cost', 50],
  ] as const)('limits typed %s values to the accepted maximum', async (section, label, key, max) => {
    const { onChange } = renderEditor()
    const { number, row } = await field(section, label)
    fireEvent.click(number())
    const input = within(row).getByRole('spinbutton')
    fireEvent.change(input, { target: { value: '301' } })
    fireEvent.blur(input)
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'hiking', [key]: max })
  })

  it('reports a typed number only after an edit', async () => {
    const { onChange } = renderEditor({ profile: 'hiking', uphill_cost: 6 })
    const { number, row } = await field(/Höhe/, UPHILL)
    fireEvent.click(number())
    fireEvent.blur(within(row).getByRole('spinbutton'))
    expect(onChange).not.toHaveBeenCalled()

    fireEvent.click(number())
    fireEvent.change(within(row).getByRole('spinbutton'), { target: { value: '8' } })
    fireEvent.blur(within(row).getByRole('spinbutton'))
    expect(onChange).toHaveBeenCalledExactlyOnceWith({ profile: 'hiking', uphill_cost: 8 })
  })

  it('keeps only values that differ from the profile', async () => {
    const { onChange } = renderEditor({ profile: 'hiking', uphill_cost: 30, turn_cost: 50 })
    const { slider } = await field(/Höhe/, UPHILL)
    fireEvent.change(slider, { target: { value: '5' } })
    fireEvent.pointerUp(slider)
    expect(onChange).toHaveBeenLastCalledWith({ profile: 'hiking', turn_cost: 50 })
  })

  it('resets the values of one section', async () => {
    const { onChange } = renderEditor({ profile: 'hiking', uphill_cost: 30, turn_cost: 50 })
    fireEvent.click(screen.getAllByTitle('Sektion zurücksetzen')[0])
    expect(onChange).toHaveBeenLastCalledWith({ profile: 'hiking', turn_cost: 50 })
  })
})
