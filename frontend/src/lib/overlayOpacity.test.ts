import { describe, expect, it } from 'vitest'
import { scaleOpacity } from './overlayOpacity'

describe('scaleOpacity', () => {
  it.each([
    ['no value', undefined, 0.5],
    ['a number', 0.8, 0.4],
    [
      'an old function of the zoom',
      {
        base: 1.2,
        stops: [
          [5, 0],
          [10, 1],
        ],
      },
      {
        base: 1.2,
        stops: [
          [5, 0],
          [10, 0.5],
        ],
      },
    ],
    [
      'an old function of a property, whose features without a value are opaque',
      { property: 'rank', stops: [[1, 0.4]] },
      { property: 'rank', stops: [[1, 0.2]], default: 0.5 },
    ],
    ['an expression without zoom', ['get', 'opacity'], ['*', 0.5, ['number', ['get', 'opacity'], 1]]],
    [
      'interpolate with the zoom',
      ['interpolate', ['linear'], ['zoom'], 5, 0.2, 10, 1],
      ['interpolate', ['linear'], ['zoom'], 5, 0.1, 10, 0.5],
    ],
    [
      'step with the zoom and an expression as a value',
      ['step', ['zoom'], 0, 8, ['get', 'opacity'], 12, 1],
      ['step', ['zoom'], 0, 8, ['*', 0.5, ['number', ['get', 'opacity'], 1]], 12, 0.5],
    ],
    [
      'a literal named like the zoom',
      ['match', ['get', 'kind'], ['literal', ['zoom']], 1, 0],
      ['*', 0.5, ['number', ['match', ['get', 'kind'], ['literal', ['zoom']], 1, 0], 1]],
    ],
    [
      'a list to compare with whose first value is named like the zoom',
      ['match', ['get', 'kind'], ['zoom', 'other'], 1, 0],
      ['*', 0.5, ['number', ['match', ['get', 'kind'], ['zoom', 'other'], 1, 0], 1]],
    ],
    [
      'a curve that uses a variable',
      ['let', 'most', 0.8, ['interpolate', ['linear'], ['zoom'], 5, 0, 10, ['var', 'most']]],
      ['let', 'most', 0.8, ['interpolate', ['linear'], ['zoom'], 5, 0, 10, ['*', 0.5, ['number', ['var', 'most'], 1]]]],
    ],
  ])('scales %s', (_, value, expected) => {
    expect(scaleOpacity(value, 0.5)).toEqual(expected)
  })

  it.each([
    ['the zoom inside another expression', ['*', ['zoom'], 0.1]],
    ['the zoom in a value of a curve', ['interpolate', ['linear'], ['zoom'], 5, ['/', ['zoom'], 20], 10, 1]],
    ['the zoom in a variable', ['let', 'z', ['zoom'], ['*', ['var', 'z'], 0.1]]],
    ['the zoom in a match', ['match', ['get', 'kind'], 'a', ['zoom'], 1]],
    ['an old function that takes the value of the feature', { type: 'identity', property: 'opacity' }],
    ['an old function without stops', { stops: [] }],
    ['an old function with text', { stops: [[5, 'full']] }],
    ['text', '0.5'],
    ['null', null],
  ])('gives up on %s', (_, value) => {
    expect(scaleOpacity(value, 0.5)).toBeNull()
  })
})
