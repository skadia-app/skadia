import { describe, expect, it } from 'vitest'
import { expandSwitch, fillTileTemplate } from './tileTemplate'

describe('expandSwitch', () => {
  it('returns single template when no switch', () => {
    expect(expandSwitch('https://t.example.org/{z}/{x}/{y}.png')).toEqual(['https://t.example.org/{z}/{x}/{y}.png'])
  })
  it('expands a,b,c subdomains', () => {
    const out = expandSwitch('https://{switch:a,b,c}.tile.example.org/{z}/{x}/{y}.png')
    expect(out).toHaveLength(3)
    expect(out[0]).toBe('https://a.tile.example.org/{z}/{x}/{y}.png')
    expect(out[2]).toBe('https://c.tile.example.org/{z}/{x}/{y}.png')
  })
  it('expands multi-char tokens (matches backend reSwitch regex)', () => {
    // Backend reSwitch: [a-z0-9]+(?:,[a-z0-9]+)* — multi-char tokens must work
    const out = expandSwitch('https://tiles.example.org/{switch:q1,q2,q3}/{z}/{x}/{y}.png')
    expect(out).toHaveLength(3)
    expect(out[0]).toBe('https://tiles.example.org/q1/{z}/{x}/{y}.png')
    expect(out[1]).toBe('https://tiles.example.org/q2/{z}/{x}/{y}.png')
    expect(out[2]).toBe('https://tiles.example.org/q3/{z}/{x}/{y}.png')
  })
})

describe('fillTileTemplate', () => {
  const tile = { z: 3, x: 4, y: 2 }

  it('fills zoom, column and row, also when a placeholder repeats', () => {
    expect(fillTileTemplate('https://t.example.org/{z}/{x}/{y}.png?level={z}', tile)).toBe(
      'https://t.example.org/3/4/2.png?level=3',
    )
  })

  it('spreads tiles over the servers', () => {
    const template = 'https://{switch:a,b}.example.org/{z}/{x}/{y}.png'
    expect(fillTileTemplate(template, tile)).toBe('https://a.example.org/3/4/2.png')
    expect(fillTileTemplate(template, { ...tile, x: 5 })).toBe('https://b.example.org/3/5/2.png')
  })

  it('accepts older forms for resolution and server', () => {
    expect(fillTileTemplate('https://{s}.example.org/{Z}/{X}/{Y}{r}.png', tile)).toBe('https://a.example.org/3/4/2.png')
    expect(fillTileTemplate('https://t.example.org/{z}/{x}/{y}{ratio}.png', tile)).toBe(
      'https://t.example.org/3/4/2.png',
    )
  })

  it.each(['{-y}', '{quadkey}', '{bbox-epsg-3857}', '{unknown}', '{constructor}'])(
    'returns null for the unsupported placeholder %s',
    placeholder => {
      expect(fillTileTemplate(`https://t.example.org/{z}/{x}/${placeholder}`, tile)).toBeNull()
    },
  )
})
