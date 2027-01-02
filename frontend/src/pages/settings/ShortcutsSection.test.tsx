import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useShortcut } from '@/hooks/useShortcut'
import { ShortcutsSection } from './ShortcutsSection'

vi.mock('@/lib/shortcuts/list', () => ({
  SHORTCUTS: {
    undo: { group: 'editing', combo: 'mod+z', changeable: false, eitherCommand: true },
    redo: { group: 'editing', combo: 'mod+shift+d', changeable: true },
  },
}))
vi.mock('@/providers/UserProvider', () => ({ ANONYMOUS_USER_ID: 'anon', useCurrentUserId: () => 'anna' }))
const addToast = vi.fn()
vi.mock('@/lib/toast', () => ({ useToast: () => ({ addToast }) }))

const triggered = vi.fn()
function Page() {
  useShortcut('redo', { onPress: triggered, enabled: true })
  return <ShortcutsSection />
}

const row = (name: string) => within(screen.getByText(name).closest('li') as HTMLElement)
const button = (name: string) => row('Wiederholen').getByRole('button', { name })
const press = (init: KeyboardEventInit) => fireEvent.keyDown(document.activeElement ?? document.body, init)

beforeEach(() => {
  localStorage.clear()
  triggered.mockReset()
  addToast.mockReset()
  vi.restoreAllMocks()
  render(<Page />)
})

it('shows fixed shortcuts without buttons', () => {
  expect(row('Rückgängig').getByText('Strg + Z')).toBeInTheDocument()
  expect(row('Rückgängig').queryByRole('button')).toBeNull()
  expect(row('Wiederholen').getByText('Strg + Umschalt + D')).toBeInTheDocument()
  expect(row('Wiederholen').queryByRole('button', { name: 'Zurücksetzen' })).toBeNull()
})

it('records new keys without triggering them, and goes back to the default', () => {
  fireEvent.click(button('Ändern'))
  expect(button('Abbrechen')).toHaveFocus()
  press({ key: 'Alt', altKey: true })
  press({ key: 'k', altKey: true })
  press({ key: 'k', altKey: true, repeat: true })

  expect(row('Wiederholen').getByText('Alt + K')).toBeInTheDocument()
  expect(button('Ändern')).toHaveFocus()
  fireEvent.click(button('Zurücksetzen'))
  expect(row('Wiederholen').getByText('Strg + Umschalt + D')).toBeInTheDocument()
  expect(button('Ändern')).toHaveFocus()
})

it('does not trigger the shortcut whose keys are pressed while recording', () => {
  fireEvent.click(button('Ändern'))
  press({ key: 'D', ctrlKey: true, shiftKey: true })
  expect(triggered).not.toHaveBeenCalled()
  press({ key: 'D', ctrlKey: true, shiftKey: true })
  expect(triggered).toHaveBeenCalledTimes(1)
})

describe('a refused combination', () => {
  it.each([
    [{ key: 'z', ctrlKey: true }, 'Diese Tasten sind schon mit „Rückgängig“ belegt.'],
    [{ key: 't', ctrlKey: true }, 'Diese Tasten braucht der Browser oder das Betriebssystem selbst.'],
    [{ key: 'k' }, 'Drücke zusätzlich Strg oder Alt. Ohne sie gehen nur Funktionstasten.'],
    [
      { key: '@', ctrlKey: true, altKey: true, modifierAltGraph: true },
      'Mit diesen Tasten schreibst du ein Sonderzeichen.',
    ],
  ])('keeps the old keys for %j and says why', (init, reason) => {
    fireEvent.click(button('Ändern'))
    expect(press(init)).toBe(false)
    expect(row('Wiederholen').getByRole('status')).toHaveTextContent(reason)
    press({ key: 'Escape' })
    expect(row('Wiederholen').getByText('Strg + Umschalt + D')).toBeInTheDocument()
    expect(row('Wiederholen').getByRole('status')).toBeEmptyDOMElement()
    expect(localStorage.length).toBe(0)
  })

  it('asks for another key after modifiers alone', () => {
    fireEvent.click(button('Ändern'))
    press({ key: 'Control', ctrlKey: true })
    expect(row('Wiederholen').getByRole('status')).toBeEmptyDOMElement()
    fireEvent.keyUp(button('Abbrechen'), { key: 'Control' })
    expect(row('Wiederholen').getByRole('status')).toHaveTextContent('Drücke dazu noch eine weitere Taste.')
  })
})

it('lets Tab leave and stops recording with the focus', () => {
  fireEvent.click(button('Ändern'))
  expect(press({ key: 'Tab' })).toBe(true)
  fireEvent.blur(button('Abbrechen'))
  expect(button('Ändern')).toBeInTheDocument()
})

it.each(['Enter', ' '])('cancels with the key that presses the focused button (%j)', key => {
  fireEvent.click(button('Ändern'))
  press({ key })
  expect(button('Ändern')).toHaveFocus()
  expect(row('Wiederholen').getByRole('status')).toBeEmptyDOMElement()
})

it('keeps the focus while Cancel is clicked', () => {
  fireEvent.click(button('Ändern'))
  expect(fireEvent.mouseDown(button('Abbrechen'))).toBe(false)
  fireEvent.click(button('Abbrechen'))
  expect(button('Ändern')).toBeInTheDocument()
})

it('uses the symbols of a Mac there', () => {
  vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel')
  cleanup()
  render(<Page />)
  expect(row('Wiederholen').getByText('Umschalt + Befehl + D')).toBeInTheDocument()
  expect(row('Wiederholen').getByText('⌘')).toBeInTheDocument()
})

it('switches a shortcut off', () => {
  fireEvent.click(button('Ausschalten'))
  expect(row('Wiederholen').getByText('Ausgeschaltet')).toBeInTheDocument()
  expect(row('Wiederholen').queryByRole('button', { name: 'Ausschalten' })).toBeNull()
  press({ key: 'D', ctrlKey: true, shiftKey: true })
  expect(triggered).not.toHaveBeenCalled()
})

it('says so when the browser cannot store the change', () => {
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
    throw new DOMException('full', 'QuotaExceededError')
  })
  fireEvent.click(button('Ausschalten'))
  expect(addToast).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', duration: 0 }))
  expect(row('Wiederholen').getByText('Strg + Umschalt + D')).toBeInTheDocument()
})
