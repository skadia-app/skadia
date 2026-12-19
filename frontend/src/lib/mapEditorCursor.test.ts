import { describe, expect, it } from 'vitest'
import { setMapEditorCursor } from './mapEditorCursor'

describe('setMapEditorCursor', () => {
  it.each(['pze', 'ze'] as const)('sets and clears only the %s editor cursor classes', scope => {
    const el = document.createElement('div')
    const otherScope = scope === 'pze' ? 'ze' : 'pze'
    el.className = `layout ${otherScope}-cursor-crosshair`
    setMapEditorCursor(el, scope, 'crosshair')
    expect(el.classList.contains(`${scope}-cursor-crosshair`)).toBe(true)
    setMapEditorCursor(el, scope, 'grabbing')
    expect(el.classList.contains(`${scope}-cursor-crosshair`)).toBe(false)
    expect(el.classList.contains(`${scope}-cursor-grabbing`)).toBe(true)
    setMapEditorCursor(el, scope, '')
    expect(el.className).toBe(`layout ${otherScope}-cursor-crosshair`)
  })
})
