import { fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { type ComponentProps, useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { TerrainPanel } from './TerrainPanel'
import { terrainPlot } from './terrainPlot'
import type { Sample, Span } from './types'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

const samples: Sample[] = [
  { point: { lat: 1, lng: 1 }, distance: 0, height: 0 },
  { point: { lat: 1, lng: 1.001 }, distance: 20, height: 10 },
  { point: { lat: 1, lng: 1.002 }, distance: 50, height: null },
  { point: { lat: 1, lng: 1.003 }, distance: 80, height: 30 },
  { point: { lat: 1, lng: 1.004 }, distance: 100, height: 20 },
]

function defaults(overrides: Partial<ComponentProps<typeof TerrainPanel>> = {}) {
  return {
    samples,
    pending: false,
    error: false,
    retry: vi.fn(),
    span: null,
    onSpan: vi.fn(),
    onHover: vi.fn(),
    onFit: vi.fn(),
    air: false,
    ...overrides,
  }
}

function controlledPanel(props: ComponentProps<typeof TerrainPanel>) {
  function Controlled() {
    const [span, setSpan] = useState<Span | null>(props.span)
    return (
      <TerrainPanel
        {...props}
        span={span}
        onSpan={next => {
          setSpan(next)
          props.onSpan(next)
        }}
      />
    )
  }
  return render(<Controlled />)
}

function chart() {
  const slider = screen.getByRole('slider')
  Object.defineProperty(slider, 'setPointerCapture', { value: vi.fn() })
  vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(10, 0, 100, 100))
  return slider
}

function pointer(clientX: number, pointerType = 'mouse') {
  return { clientX, pointerId: 1, pointerType, button: 0, isPrimary: true }
}

function button(key: string) {
  return screen.getByRole('button', { name: i18n.t(`map.ruler.terrain.${key}`) })
}

function expectMetric(key: string, value: string) {
  const label = screen.getByText(i18n.t(key), { selector: 'dt' })
  expect(within(label.parentElement!).getByText(value, { selector: 'dd' })).toBeVisible()
}

describe('TerrainPanel', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('keeps gap probes selectable, using cumulative distance and the earlier probe on a tie', () => {
    const props = defaults()
    render(<TerrainPanel {...props} />)
    const slider = chart()

    fireEvent.pointerMove(slider, pointer(45))
    expect(props.onHover).toHaveBeenLastCalledWith(1)
    expectMetric('routePlanner.profileChart.tooltip.elevation', '10 m')
    expectMetric('routePlanner.profileChart.tooltip.grade', 'Unknown')

    fireEvent.pointerMove(slider, pointer(60))
    expect(props.onHover).toHaveBeenLastCalledWith(2)
    expectMetric('map.ruler.terrain.distanceFromStart', '50 m')
    expectMetric('routePlanner.profileChart.tooltip.elevation', 'Unknown')
    expectMetric('map.ruler.terrain.difference', '+20 m')
    expectMetric('map.ruler.terrain.meanGrade', '+20.0 %')
    expectMetric('routePlanner.panel.ascent', 'Unknown')
    expect(props.onSpan).not.toHaveBeenCalled()
    expect(props.onFit).not.toHaveBeenCalled()
  })

  it('sets the boundaries independently with the keyboard and only fits on request', async () => {
    const user = userEvent.setup()
    const props = defaults()
    controlledPanel(props)
    await user.tab()
    expect(screen.getByRole('slider')).toHaveFocus()
    expectMetric('routePlanner.profileChart.tooltip.elevation', '0 m')
    await user.keyboard('{ArrowRight}')
    expect(props.onHover).toHaveBeenLastCalledWith(1)
    await user.tab()
    await user.tab()
    expect(button('setEnd')).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(props.onSpan).not.toHaveBeenCalled()
    await user.tab({ shift: true })
    await user.tab({ shift: true })
    await user.keyboard('{Home}')
    await user.tab()
    expect(button('setStart')).toHaveFocus()
    await user.keyboard('{Enter}')

    expect(props.onSpan).toHaveBeenLastCalledWith([0, 1])
    expectMetric('routePlanner.panel.distance', '20 m')
    expectMetric('routePlanner.panel.ascent', '10 m')
    expectMetric('routePlanner.panel.descent', '0 m')
    expect(props.onFit).not.toHaveBeenCalled()
    await user.click(button('fitSelection'))
    expect(props.onFit).toHaveBeenCalledOnce()
    await user.click(button('wholeMeasurement'))
    expect(props.onSpan).toHaveBeenLastCalledWith(null)
    expectMetric('routePlanner.panel.distance', '100 m')
  })

  it('commits a backwards touch drag, preserves selection on cancel and collapses equal bounds', () => {
    const props = defaults({ span: [0, 1] })
    controlledPanel(props)
    const slider = chart()
    const touch = (x: number) => pointer(x, 'touch')
    fireEvent.pointerDown(slider, touch(110))
    fireEvent.pointerMove(slider, touch(60))
    fireEvent.pointerCancel(slider, touch(60))
    expect(props.onSpan).not.toHaveBeenCalled()
    expectMetric('routePlanner.panel.distance', '20 m')

    fireEvent.pointerDown(slider, touch(110))
    fireEvent.pointerMove(slider, touch(30))
    fireEvent.pointerUp(slider, touch(30))
    expect(props.onSpan).toHaveBeenLastCalledWith([1, 4])
    expectMetric('routePlanner.panel.distance', '80 m')

    fireEvent.pointerDown(slider, touch(110))
    fireEvent.pointerUp(slider, touch(110))
    expect(props.onSpan).toHaveBeenCalledOnce()
    fireEvent.click(button('setStart'))
    expect(props.onSpan).toHaveBeenLastCalledWith(null)
    expect(props.onHover).toHaveBeenLastCalledWith(4)
    expectMetric('map.ruler.terrain.distanceFromStart', '100 m')
    expectMetric('routePlanner.panel.distance', '100 m')
  })

  it('replaces stale profiles while loading and lets failed loads be retried', async () => {
    const props = defaults()
    const { rerender } = render(<TerrainPanel {...props} />)
    rerender(<TerrainPanel {...props} pending />)
    expect(screen.queryByRole('slider')).not.toBeInTheDocument()
    rerender(<TerrainPanel {...props} samples={[]} error />)
    await userEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))
    expect(props.retry).toHaveBeenCalledOnce()

    rerender(<TerrainPanel {...props} samples={samples.map(sample => ({ ...sample, height: null }))} />)
    expect(screen.getByText(i18n.t('map.ruler.terrain.noCoverage'))).toBeVisible()
    expect(screen.getByRole('slider')).toBeVisible()
    expectMetric('routePlanner.panel.distance', '100 m')
    expectMetric('map.ruler.terrain.difference', 'Unknown')
  })
})

it('separates both strokes and fills at a missing height', () => {
  const { line, area } = terrainPlot(samples)
  expect(line.match(/M/g)).toHaveLength(2)
  expect(area.match(/Z/g)).toHaveLength(2)
})
