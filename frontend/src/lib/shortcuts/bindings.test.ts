import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { type Bindings, matchesShortcut, refusalOf, saveShortcut, useShortcutBindings } from './bindings'

// Two changeable shortcuts next to a fixed one that takes Ctrl and Cmd alike.
vi.mock('./list', () => ({
  SHORTCUTS: {
    undo: { group: 'editing', combo: 'mod+z', changeable: false, eitherCommand: true },
    redo: { group: 'editing', combo: 'mod+shift+d', changeable: true },
    later: { group: 'editing', combo: 'mod+k', changeable: true },
  },
}))

const KEY = 'skadia-shortcuts:anna'
type Id = Parameters<typeof matchesShortcut>[0]
const LATER = 'later' as Id
const press = (init: KeyboardEventInit) => new KeyboardEvent('keydown', { ctrlKey: true, ...init })
const bindingsOf = (userId = 'anna') => renderHook(() => useShortcutBindings(userId)).result.current.bindings

beforeEach(() => localStorage.clear())
afterEach(() => vi.restoreAllMocks())

it('uses the defaults until something is changed', () => {
  expect(bindingsOf()).toEqual({ undo: 'mod+z', redo: 'mod+shift+d', later: 'mod+k' })
  expect(matchesShortcut('redo', press({ key: 'D', shiftKey: true }), 'anna')).toBe(true)
  expect(matchesShortcut('redo', press({ key: 'd' }), 'anna')).toBe(false)
})

it('keeps a change for this account only and stores nothing else', () => {
  expect(saveShortcut('anna', 'redo', 'alt+d')).toBe(true)

  expect(JSON.parse(localStorage.getItem(KEY) ?? '')).toEqual({ redo: 'alt+d' })
  expect(bindingsOf().redo).toBe('alt+d')
  expect(bindingsOf('ben').redo).toBe('mod+shift+d')
  expect(matchesShortcut('redo', press({ key: 'd', ctrlKey: false, altKey: true }), 'anna')).toBe(true)
  expect(matchesShortcut('redo', press({ key: 'd', shiftKey: true }), 'anna')).toBe(false)
})

it.each([undefined, 'mod+shift+d'])('removes the entry when the default is back (%s)', combo => {
  saveShortcut('anna', 'redo', null)
  expect(bindingsOf().redo).toBeNull()
  expect(matchesShortcut('redo', press({ key: 'd', shiftKey: true }), 'anna')).toBe(false)

  saveShortcut('anna', 'redo', combo)
  expect(localStorage.getItem(KEY)).toBeNull()
  expect(bindingsOf().redo).toBe('mod+shift+d')
})

it.each([
  'not json',
  '"text"',
  '[]',
  JSON.stringify({ redo: 'mod+t' }),
  JSON.stringify({ redo: 7 }),
  JSON.stringify({ undo: 'alt+u', unknown: 'alt+x' }),
])('falls back to the defaults for %s', stored => {
  localStorage.setItem(KEY, stored)
  expect(bindingsOf()).toEqual({ undo: 'mod+z', redo: 'mod+shift+d', later: 'mod+k' })
})

it('lets a chosen key win over the default of a shortcut that came later', () => {
  localStorage.setItem(KEY, JSON.stringify({ redo: 'mod+k' }))
  expect(bindingsOf()).toMatchObject({ redo: 'mod+k', later: null })
})

it('uses the defaults and reports the failure when the browser stores nothing', () => {
  vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
    throw new DOMException('blocked', 'SecurityError')
  })
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
    throw new DOMException('blocked', 'SecurityError')
  })
  expect(bindingsOf().redo).toBe('mod+shift+d')
  expect(saveShortcut('anna', 'redo', 'alt+d')).toBe(false)
})

it('keeps the choice for a shortcut of a newer version', () => {
  localStorage.setItem(KEY, JSON.stringify({ newer: 'alt+n' }))
  saveShortcut('anna', 'redo', 'alt+d')
  expect(JSON.parse(localStorage.getItem(KEY) ?? '')).toEqual({ newer: 'alt+n', redo: 'alt+d' })
})

it('stores nothing while no account is known', () => {
  expect(saveShortcut('anon', 'redo', 'alt+d')).toBe(false)
  expect(localStorage.length).toBe(0)
})

it('follows changes here and in other tabs', () => {
  const { result } = renderHook(() => useShortcutBindings('anna'))
  act(() => void saveShortcut('anna', 'redo', 'alt+d'))
  expect(result.current.bindings.redo).toBe('alt+d')
  expect(result.current.isChanged('redo')).toBe(true)

  localStorage.removeItem(KEY)
  act(() => void window.dispatchEvent(new StorageEvent('storage', { key: KEY })))
  expect(result.current.bindings.redo).toBe('mod+shift+d')
  expect(result.current.isChanged('redo')).toBe(false)
})

describe('refusalOf', () => {
  const bindings = { undo: 'mod+z', redo: 'mod+shift+d', [LATER]: null } as Bindings

  it('names the shortcut that has the keys', () => {
    expect(refusalOf(LATER, 'mod+shift+d', bindings)).toEqual({ reason: 'taken', by: 'redo' })
    expect(refusalOf('redo', 'mod+shift+d', bindings)).toBeNull()
    expect(refusalOf('redo', 'mod+k', bindings)).toBeNull()
    expect(refusalOf('redo', 'mod+t', bindings)).toEqual({ reason: 'reserved' })
  })

  it('counts Ctrl on a Mac as taken where a shortcut accepts both', () => {
    vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel')
    expect(refusalOf('redo', 'ctrl+z', bindings)).toEqual({ reason: 'taken', by: 'undo' })
  })
})
