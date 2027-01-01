import { afterEach, describe, expect, it, vi } from 'vitest'
import de from '@/i18n/locales/de.json'
import { comboOf, comboProblem, splitCombo } from './combo'
import { SHORTCUT_IDS } from './bindings'
import { type Shortcut, SHORTCUTS } from './list'

const press = (init: KeyboardEventInit) => new KeyboardEvent('keydown', init)
const onMac = () => vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel')

afterEach(() => vi.restoreAllMocks())

describe('comboOf', () => {
  it.each([
    [{ key: 'd', ctrlKey: true, shiftKey: true }, 'mod+shift+d'],
    // Caps lock and Shift change the case, not the key.
    [{ key: 'D', ctrlKey: true, shiftKey: true }, 'mod+shift+d'],
    [{ key: 'z', code: 'KeyY', ctrlKey: true }, 'mod+z'],
    [{ key: '+', ctrlKey: true }, 'mod++'],
    [{ key: ' ', altKey: true }, 'alt+space'],
    [{ key: 'F2' }, 'f2'],
    [{ key: 'k', metaKey: true }, 'meta+k'],
  ])('reads %j as %s', (init, combo) => {
    expect(comboOf(press(init))).toBe(combo)
  })

  it('takes Cmd for Ctrl on a Mac, where Ctrl is a key of its own', () => {
    onMac()
    expect(comboOf(press({ key: 'd', metaKey: true, shiftKey: true }))).toBe('mod+shift+d')
    expect(comboOf(press({ key: 'd', ctrlKey: true }))).toBe('ctrl+d')
  })

  it.each([
    ['a modifier alone', { key: 'Control', ctrlKey: true }],
    ['a dead key', { key: 'Dead', ctrlKey: true }],
    ['AltGr', { key: '@', ctrlKey: true, altKey: true, modifierAltGraph: true }],
    ['a running input method', { key: 'd', ctrlKey: true, isComposing: true }],
  ])('ignores %s', (_name, init) => {
    expect(comboOf(press(init))).toBeNull()
  })

  it('leaves the characters of Option to a Mac', () => {
    onMac()
    expect(comboOf(press({ key: '∂', metaKey: true, altKey: true }))).toBeNull()
    expect(comboOf(press({ key: 'F2', altKey: true }))).toBe('alt+f2')
  })
})

it('splits a combination whose key is the plus sign', () => {
  expect(splitCombo('mod+shift++')).toEqual({ modifiers: ['mod', 'shift'], key: '+' })
  expect(splitCombo('+')).toEqual({ modifiers: [], key: '+' })
})

describe('comboProblem', () => {
  it.each(['mod+shift+d', 'mod+k', 'alt+d', 'mod+space', 'f2', 'shift+f2', 'mod+alt+k'])('allows %s', combo => {
    expect(comboProblem(combo)).toBeNull()
  })

  it.each(['d', 'shift+d', 'space', 'enter'])('wants a modifier for %s', combo => {
    expect(comboProblem(combo)).toBe('needsModifier')
  })

  it.each([
    'mod+t',
    'mod+w',
    'mod+shift+n',
    'mod+r',
    'f5',
    'mod+c',
    'mod+v',
    'mod+x',
    'mod+a',
    'mod+1',
    'mod+d',
    'mod+e',
    'mod+g',
    'mod+h',
    'mod+j',
    'mod+o',
    'meta+k',
    'mod+enter',
    'mod+arrowleft',
    'alt+tab',
  ])('leaves %s to the browser', combo => {
    expect(comboProblem(combo)).toBe('reserved')
  })

  it('knows the keys of a Mac', () => {
    expect(comboProblem('mod+m')).toBeNull()
    onMac()
    expect(comboProblem('mod+m')).toBe('reserved')
    expect(comboProblem('ctrl+d')).toBeNull()
  })
})

it('has a name, a description and a group for every shortcut', () => {
  const texts: { groups: object; items: object } = de.settings.shortcuts
  for (const id of SHORTCUT_IDS) {
    expect(texts.items).toHaveProperty(id, { name: expect.any(String), description: expect.any(String) })
    expect(texts.groups).toHaveProperty(SHORTCUTS[id].group)
  }
})

it('has no two shortcuts with the same default, and none a user could not choose', () => {
  const entries: Shortcut[] = SHORTCUT_IDS.map(id => SHORTCUTS[id])
  const combos = entries.map(entry => entry.combo)
  expect(new Set(combos).size).toBe(combos.length)
  for (const entry of entries) if (entry.changeable) expect(comboProblem(entry.combo)).toBeNull()
})
