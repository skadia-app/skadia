import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { createRef } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ToastProvider } from '@/lib/toast'
import { LocationMenu } from './LocationMenu'

const button = (key: string) => screen.getByRole('button', { name: i18n.t(key) })
const panel = () => screen.getByLabelText(i18n.t('map.locationMenu.title'))
const submenu = (key = 'map.compare.title') => screen.queryByRole('group', { name: i18n.t(key) })
const close = vi.fn()

let mapWidth = 1000

beforeEach(() => {
  close.mockClear()
  vi.useFakeTimers()
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
  // The menu measures 288 × 300, a submenu 200 × 100 and the map 500 in height. The rows are at 250.
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
    const [x, y] = [parseInt(this.style.left || '0'), parseInt(this.style.top || '0')]
    if (this.getAttribute('role') === 'dialog') return new DOMRect(x, y, 288, 300)
    if (this.getAttribute('role') === 'group') return new DOMRect(x, y, 200, 100)
    if (this.hasAttribute('aria-expanded')) return new DOMRect(x, 250, 280, 40)
    return new DOMRect(0, 0, mapWidth, 500)
  })
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function renderMenu(width = 1000, x = 20) {
  mapWidth = width
  const tools = {
    compare: { available: true, start: vi.fn() },
    search: { available: true, start: vi.fn() },
    summits: { available: true, open: vi.fn() },
  }
  const client = new QueryClient()
  client.setQueryData(['capabilities'], {})
  render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <LocationMenu
          selection={{ point: { lat: 1, lng: 2 }, x, y: 50, zoom: 8 }}
          menu={createRef()}
          close={close}
          openNewTag={vi.fn()}
          tools={tools}
        />
      </ToastProvider>
    </QueryClientProvider>,
  )
}

const click = (key: string) => fireEvent.click(button(key), { detail: 1 })
const press = (key: string, shiftKey = false) => fireEvent.keyDown(document.activeElement!, { key, shiftKey })
function hover(key: string, ms: number) {
  fireEvent.pointerMove(button(key), { pointerType: 'mouse' })
  act(() => void vi.advanceTimersByTime(ms))
}

it.each([
  ['right', 20, '324px'],
  ['left', 900, '396px'],
])('opens a submenu beside the menu on the %s, level with its row', (_, x, left) => {
  renderMenu(1000, x)
  click('map.compare.title')
  expect(submenu()!.style).toMatchObject({ left, top: '250px' })
  expect(panel()).not.toContainElement(submenu())
  expect(button('map.compare.title')).toHaveAttribute('aria-expanded', 'true')
  expect(button('map.compare.title')).toHaveAttribute('aria-controls', submenu()!.id)
  expect(screen.queryByText(i18n.t('common.back'))).toBeNull()
})

it('shows a submenu in place of the menu where it fits on neither side', () => {
  renderMenu(375)
  hover('map.compare.title', 1000)
  expect(submenu()).toBeNull()
  click('map.compare.title')
  expect(submenu()!.style).toMatchObject({ left: panel().style.left, top: panel().style.top })
  expect(panel()).not.toBeVisible()
  expect(button('map.compare.maps')).toHaveFocus()
  press('Tab', true)
  expect(button('map.compare.maps')).toHaveFocus()
  button('common.back').focus()
  press('Tab', true)
  expect(button('map.compare.periods')).toHaveFocus()
  press('Tab')
  expect(button('common.back')).toHaveFocus()
  click('common.back')
  expect(submenu()).toBeNull()
  expect(panel()).toBeVisible()
  expect(button('map.compare.title')).toHaveFocus()
  expect(close).not.toHaveBeenCalled()
})

it('opens a submenu for a resting mouse and keeps it on the way there and for a click', () => {
  renderMenu()
  const row = button('map.compare.title')
  fireEvent.pointerMove(row, { pointerType: 'touch' })
  act(() => void vi.advanceTimersByTime(1000))
  expect(submenu()).toBeNull()
  hover('map.compare.title', 100)
  expect(submenu()).toBeNull()
  hover('map.compare.title', 50)
  expect(submenu()).toBeVisible()
  click('map.compare.title')
  expect(submenu()).toBeVisible()
  // Across another row into the submenu.
  for (let i = 0; i < 5; i++) hover('map.locationMenu.newTag', 200)
  fireEvent.pointerLeave(panel())
  act(() => void vi.advanceTimersByTime(1000))
  expect(submenu()).toBeVisible()
  hover('map.locationMenu.newTag', 300)
  expect(submenu()).toBeNull()
})

it('opens and leaves a submenu by keyboard and returns the focus to its row', () => {
  renderMenu()
  const row = button('map.compare.title')
  for (const leave of ['Escape', 'ArrowLeft']) {
    row.focus()
    press('ArrowRight')
    expect(button('map.compare.maps')).toHaveFocus()
    press(leave)
    expect(submenu()).toBeNull()
    expect(row).toHaveFocus()
  }
  // Enter and Space arrive as a click without a pointer.
  fireEvent.click(row)
  expect(button('map.compare.maps')).toHaveFocus()
  press('Tab', true)
  expect(submenu()).toBeNull()
  expect(row).toHaveFocus()

  click('map.compare.title')
  row.focus()
  press('Tab')
  expect(button('map.compare.maps')).toHaveFocus()
  button('map.compare.periods').focus()
  press('Tab')
  // The browser goes on from here.
  expect(row).toHaveFocus()
  act(() => button('map.locationMenu.newTag').focus())
  expect(submenu()).toBeNull()
  expect(close).not.toHaveBeenCalled()
  press('Escape')
  expect(close).toHaveBeenCalledOnce()
})

it('has one submenu open and lists the search between two points before the areas', () => {
  renderMenu()
  click('map.compare.title')
  hover('map.tourSearch.title', 300)
  expect(submenu()).toBeNull()
  const search = submenu('map.tourSearch.title')!
  expect([...search.querySelectorAll('button, p')].map(e => e.textContent)).toEqual(
    ['passages.between', 'passages.area', 'viewport', 'circle', 'rectangle'].map(key =>
      i18n.t('map.tourSearch.' + key),
    ),
  )
  fireEvent.click(button('map.tourSearch.title'))
  expect(button('map.tourSearch.passages.between')).toHaveFocus()
})
