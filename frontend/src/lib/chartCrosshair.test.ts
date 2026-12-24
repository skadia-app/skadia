import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import i18n from 'i18next'
import '@/i18n/i18n'
import { crosshairFormat, withCrosshairFormats } from './chartCrosshair'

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
