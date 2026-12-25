import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import i18n from 'i18next'
import '@/i18n/i18n'
import { crosshairFormat, sliderDay, withAxisFormats, withCrosshairFormats } from './chartCrosshair'

type Labelled = {
  axisPointer?: { snap?: boolean; label?: { color?: string; formatter: (p: { value: unknown }) => string } }
}

const cross = { tooltip: { axisPointer: { type: 'cross' } } }
const at = (axis: unknown, value: unknown) => (axis as Labelled).axisPointer?.label?.formatter({ value })

const language = i18n.language
beforeEach(() => i18n.changeLanguage('de'))
afterEach(() => i18n.changeLanguage(language))

describe('withCrosshairFormats', () => {
  it('writes numbers in the active language where the axis has no format', () => {
    const { xAxis, yAxis } = withCrosshairFormats({ ...cross, xAxis: { type: 'log' }, yAxis: { type: 'value' } })
    expect(at(yAxis, 53.28471)).toBe('53,3')
    expect(at(yAxis, 1234.5678)).toBe('1.235')
    expect(at(yAxis, -7.04)).toBe('\u22127')
    expect(at(xAxis, 53.28471)).toBe('53,3')
  })

  it('uses the format of each axis', () => {
    const { yAxis } = withCrosshairFormats({
      ...cross,
      yAxis: [{ type: 'value', axisLabel: { formatter: (v: number) => `${Math.round(v)} W` } }, { type: 'value' }],
    })
    const [power, plain] = yAxis as unknown[]
    expect(at(power, 211.7)).toBe('212 W')
    expect(at(plain, 0.25)).toBe('0,3')
  })

  it('keeps a format of the crosshair and its other settings', () => {
    const { xAxis, yAxis } = withCrosshairFormats({
      ...cross,
      xAxis: { type: 'value', axisLabel: { formatter: () => '3k' }, axisPointer: crosshairFormat(v => `${v} km`) },
      yAxis: { type: 'value', axisPointer: { snap: true, label: { color: 'red' } } },
    })
    expect(at(xAxis, 3120)).toBe('3120 km')
    expect((yAxis as Labelled).axisPointer).toMatchObject({ snap: true, label: { color: 'red' } })
    expect(at(yAxis, 2.5)).toBe('2,5')
  })

  it('leaves names on an axis and charts without a crosshair alone', () => {
    const names = { type: 'category', data: ['a'] }
    expect(withCrosshairFormats({ ...cross, xAxis: names }).xAxis).toBe(names)
    const line = { tooltip: { axisPointer: { type: 'line' } }, yAxis: { type: 'value' } }
    expect(withCrosshairFormats(line)).toBe(line)
  })
})

describe('withAxisFormats', () => {
  const tick = (axis: unknown, value: number) =>
    (axis as { axisLabel: { formatter: (value: number) => string } }).axisLabel.formatter(value)

  it('writes the numbers at the ticks in the active language and keeps small steps apart', () => {
    const { xAxis, yAxis } = withAxisFormats({ xAxis: { type: 'log' }, yAxis: [{ type: 'value' }] })
    expect(tick(xAxis, 1000)).toBe('1.000')
    const [axis] = yAxis as unknown[]
    expect(tick(axis, 0.5)).toBe('0,5')
    expect(tick(axis, 0.0025)).toBe('0,0025')
    expect(tick(axis, 0.1 + 0.2)).toBe('0,3')
    expect(tick(axis, -1234.25)).toBe('\u22121.234,25')
  })

  it('keeps a format of the axis, its other settings and axes of names', () => {
    const formatter = (v: number) => `${v} W`
    const names = { type: 'category', data: ['a'] }
    const { xAxis, yAxis } = withAxisFormats({
      xAxis: names,
      yAxis: [
        { type: 'value', axisLabel: { formatter } },
        { type: 'value', axisLabel: { color: 'red' } },
      ],
    })
    expect(xAxis).toBe(names)
    const [own, plain] = yAxis as { axisLabel: Record<string, unknown> }[]
    expect(own.axisLabel.formatter).toBe(formatter)
    expect(plain.axisLabel.color).toBe('red')
  })

  it('leaves the coarser numbers of the crosshair as they are', () => {
    const { yAxis } = withAxisFormats({ ...cross, yAxis: { type: 'value' } })
    expect(at(yAxis, 53.28471)).toBe('53,3')
    expect(tick(yAxis, 53.25)).toBe('53,25')
  })
})

describe('sliderDay', () => {
  it('writes the day at a handle, and nothing where there is no day', () => {
    expect(sliderDay(0, '2020-06-27')).toBe('27. Juni 2020')
    expect(sliderDay(0, '')).toBe('')
  })
})
