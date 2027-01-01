import { useEffect, useEffectEvent, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { ChevronLeft, ChevronRight, type LucideIcon } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { clampPopoverPosition, computePreviewSide } from '@/components/map/trackInspectorGeometry'

export const menuRow =
  'flex w-full items-center gap-2.5 rounded-md px-2.5 py-2.5 text-left hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT focus-visible:-outline-offset-2 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:bg-transparent'

export const menuPanel =
  'absolute pointer-events-auto max-w-[calc(100%-24px)] max-h-[calc(100%-24px)] overflow-auto overscroll-contain rounded-xl border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 text-neutral-900 dark:text-neutral-100 shadow-xl p-1 text-sm'

const GAP_PX = 4
const OPEN_MS = 150
// Long enough to cross other rows on the way into the open submenu.
const SWITCH_MS = 300

interface OpenSubmenu {
  id: string
  by: 'hover' | 'click' | 'keyboard'
}

/** The one open submenu of a menu. `rows` goes to an element inside the panel of the menu. */
export function useSubmenu() {
  const rows = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState<OpenSubmenu | null>(null)
  const id = open?.id

  // Native listeners: React would also report what happens in the submenu, which is rendered beside the panel.
  useEffect(() => {
    const panel = rows.current?.closest<HTMLElement>('[role=dialog]')
    if (!panel) return
    let timer: number | undefined
    let waiting: string | undefined
    const submenuAt = (e: Event) => (e.target as Element).closest('button[aria-expanded]:enabled')?.id
    function stop() {
      window.clearTimeout(timer)
      waiting = undefined
    }
    function onPointerMove(e: PointerEvent) {
      if (e.pointerType !== 'mouse') return
      const next = submenuAt(e)
      if (next === id) return stop()
      // An open submenu stays while the mouse is moving, as it may be on its way there.
      if (!id && next === waiting) return
      stop()
      waiting = next
      timer = window.setTimeout(() => setOpen(next ? { id: next, by: 'hover' } : null), id ? SWITCH_MS : OPEN_MS)
    }
    function onFocusIn(e: FocusEvent) {
      if (submenuAt(e) !== id) setOpen(null)
    }
    panel.addEventListener('pointermove', onPointerMove)
    panel.addEventListener('pointerleave', stop)
    panel.addEventListener('focusin', onFocusIn)
    return () => {
      stop()
      panel.removeEventListener('pointermove', onPointerMove)
      panel.removeEventListener('pointerleave', stop)
      panel.removeEventListener('focusin', onFocusIn)
    }
  }, [id])

  return { rows, submenu: { open, setOpen } }
}

interface SubmenuProps {
  submenu: ReturnType<typeof useSubmenu>['submenu']
  icon: LucideIcon
  label: string
  available: boolean
  /** Why the submenu is not available. */
  hint?: string
  children: ReactNode
}

/** A row of the menu that opens further rows in a panel beside the menu. */
export function Submenu({ submenu: { open, setOpen }, icon: Icon, label, available, hint, children }: SubmenuProps) {
  const id = useId()
  const [row, setRow] = useState<HTMLButtonElement | null>(null)
  const by = available && open?.id === id ? open.by : null
  const reason = available ? undefined : hint

  return (
    <>
      <button
        ref={setRow}
        id={id}
        type="button"
        className={menuRow + (by ? ' bg-neutral-100 dark:bg-neutral-800' : '')}
        disabled={!available}
        aria-expanded={by !== null}
        aria-controls={by ? id + 'entries' : undefined}
        aria-describedby={reason ? id + 'reason' : undefined}
        // Keys and assistive technology click without a pointer, so with a detail of 0.
        onClick={e => setOpen({ id, by: e.detail ? 'click' : 'keyboard' })}
        onKeyDown={e => {
          if (e.key !== 'ArrowRight' && !(by && e.key === 'Tab' && !e.shiftKey)) return
          e.preventDefault()
          e.stopPropagation()
          setOpen({ id, by: 'keyboard' })
        }}
      >
        <Icon aria-hidden="true" className="size-4 shrink-0" />
        {label}
        <ChevronRight aria-hidden="true" className="ml-auto size-4 shrink-0" />
      </button>
      {reason && (
        <p id={id + 'reason'} className="px-2.5 pb-1 text-xs">
          {reason}
        </p>
      )}
      {row && by && (
        <SubmenuPanel id={id + 'entries'} row={row} by={by} close={() => setOpen(null)}>
          {children}
        </SubmenuPanel>
      )}
    </>
  )
}

interface PanelProps {
  id: string
  row: HTMLButtonElement
  by: OpenSubmenu['by']
  close: () => void
  children: ReactNode
}

function SubmenuPanel({ id, row, by, close, children }: PanelProps) {
  const { t } = useTranslation()
  const box = useRef<HTMLDivElement>(null)
  const entries = useRef<HTMLDivElement>(null)
  // Without room on either side the submenu takes the place of the menu.
  const [inPlace, setInPlace] = useState(false)
  const menu = row.closest<HTMLElement>('[role=dialog]')!
  const container = menu.parentElement!

  const findNoRoom = useEffectEvent(() => {
    // Swapping the menu under a passing mouse would put another row below it.
    if (by === 'hover') close()
    else setInPlace(true)
  })

  useLayoutEffect(() => {
    const panel = box.current!
    function position() {
      const map = container.getBoundingClientRect()
      const main = menu.getBoundingClientRect()
      const size = panel.getBoundingClientRect()
      const left = main.left - map.left
      let x = left
      let y = main.top - map.top
      if (!inPlace) {
        const side = computePreviewSide(left, main.width, size.width, map.width, GAP_PX)
        x = side === 'right' ? left + main.width + GAP_PX : left - GAP_PX - size.width
        y = row.getBoundingClientRect().top - map.top - panel.clientTop - entries.current!.offsetTop
      }
      const pos = clampPopoverPosition({ x, y }, map, size)
      if (!inPlace && pos.x !== x) return findNoRoom()
      panel.style.left = pos.x + 'px'
      panel.style.top = pos.y + 'px'
    }
    position()
    if (inPlace) menu.style.visibility = 'hidden'
    menu.addEventListener('scroll', position)
    return () => {
      menu.style.visibility = ''
      menu.removeEventListener('scroll', position)
    }
  }, [container, menu, row, inPlace])

  useLayoutEffect(() => {
    if (by === 'keyboard' || inPlace)
      entries.current!.querySelector<HTMLElement>('button:enabled')?.focus({ preventScroll: true })
  }, [by, inPlace])

  // However the submenu closes, a focus inside it returns to its row.
  useLayoutEffect(() => {
    const panel = box.current!
    return () => {
      if (panel.contains(document.activeElement)) row.focus({ preventScroll: true })
    }
  }, [row])

  function handleTab(e: React.KeyboardEvent) {
    const buttons = [...box.current!.querySelectorAll<HTMLElement>('button:enabled')]
    const first = buttons[0]
    const last = buttons[buttons.length - 1]
    const ends = e.shiftKey ? [first, box.current] : [last]
    if (!ends.includes(document.activeElement as HTMLElement)) return
    if (!inPlace && !e.shiftKey) {
      // Tab goes on from the row, or from the start if that is the last one of the menu.
      row.focus()
      return
    }
    e.preventDefault()
    e.stopPropagation()
    if (inPlace) (e.shiftKey ? last : first).focus()
    else close()
  }

  function handleKeyDown(e: React.KeyboardEvent) {
    if (e.key === 'Tab') handleTab(e)
    if (e.key !== 'Escape' && e.key !== 'ArrowLeft') return
    e.preventDefault()
    e.stopPropagation()
    close()
  }

  // Inside the element that counts as the menu for clicks, but outside its scrolling panel, which would clip it.
  return createPortal(
    <div
      ref={box}
      id={id}
      role="group"
      aria-labelledby={row.id}
      tabIndex={-1}
      onKeyDown={handleKeyDown}
      className={menuPanel + ' outline-none ' + (inPlace ? 'w-72' : 'w-max min-w-48')}
    >
      {inPlace && (
        <div className="mb-1 border-b border-neutral-200 dark:border-neutral-700 pb-1">
          <button type="button" className={menuRow} onClick={close}>
            <ChevronLeft aria-hidden="true" className="size-4 shrink-0" />
            {t('common.back')}
          </button>
        </div>
      )}
      <div ref={entries}>{children}</div>
    </div>,
    container,
  )
}
