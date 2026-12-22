import { describe, expect, it } from 'vitest'
import { layerNeedsHttpsAddress } from './mapLayerAddress'

describe('layerNeedsHttpsAddress', () => {
  it.each([
    [{ url_template: 'HTTP://maps.example.org/{z}/{x}/{y}.png' }, true],
    [{ style_url: ' http://maps.example.org/style.json' }, true],
    [{ url_template: 'https://maps.example.org/{z}/{x}/{y}.png', style_url: null }, false],
    [{}, false],
    [{ url_template: 'http://maps.example.org/{z}/{x}/{y}.png', proxy_through_backend: false }, true],
    [{ url_template: 'http://maps.example.org/{z}/{x}/{y}.png', proxy_through_backend: true }, false],
  ])('%o: %s', (layer, needed) => {
    expect(layerNeedsHttpsAddress(layer)).toBe(needed)
  })
})
