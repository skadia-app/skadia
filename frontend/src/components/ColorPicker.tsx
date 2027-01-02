import { memo, useRef, useState, useEffect, useEffectEvent } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { NO_DICTATION } from '@/lib/dictation/textField'

export interface ColorPickerProps {
  value: string
  onChange: (hex: string) => void
  /** Optional: when set, shows a save button in the popover.
   *  onChange only provides a live preview; onConfirm commits the value. */
  onConfirm?: (hex: string) => void
  /** Called when the popover closes without saving. */
  onCancel?: () => void
  /** A mixed selection has a display swatch but no initial color to save. */
  mixed?: boolean
  /** Names the swatch for screen readers. Without it, only the color is read out. */
  label?: string
  className?: string
}

const SHORT_HEX = /^#?([0-9a-f]{3})$/i

function normalizeHex(raw: string): string | null {
  const trimmed = raw.trim()
  const short = SHORT_HEX.exec(trimmed)
  const digits = short ? short[1].replace(/./g, digit => digit + digit) : trimmed.replace(/^#/, '')
  return /^[0-9a-f]{6}$/i.test(digits) ? `#${digits.toUpperCase()}` : null
}

function hsvToHex(h: number, s: number, v: number): string {
  const f = (n: number) => {
    const k = (n + h / 60) % 6
    return v - v * s * Math.max(Math.min(k, 4 - k, 1), 0)
  }
  const r = Math.round(f(5) * 255)
  const g = Math.round(f(3) * 255)
  const b = Math.round(f(1) * 255)
  return `#${r.toString(16).padStart(2, '0')}${g.toString(16).padStart(2, '0')}${b.toString(16).padStart(2, '0')}`.toUpperCase()
}

function hexToHsv(hex: string): [number, number, number] {
  const norm = normalizeHex(hex)
  if (!norm) return [0, 0, 0.5]
  const r = parseInt(norm.slice(1, 3), 16) / 255
  const g = parseInt(norm.slice(3, 5), 16) / 255
  const b = parseInt(norm.slice(5, 7), 16) / 255
  const max = Math.max(r, g, b)
  const min = Math.min(r, g, b)
  const d = max - min
  let h = 0
  if (d !== 0) {
    if (max === r) h = ((g - b) / d + 6) % 6
    else if (max === g) h = (b - r) / d + 2
    else h = (r - g) / d + 4
    h *= 60
  }
  return [h, max === 0 ? 0 : d / max, max]
}

const GW = 220 // gradient width
const GH = 150 // gradient height

/**
 * Fully custom color picker:
 * - Normal view: only a colored swatch button.
 * - Click: opens a popover with hue/saturation gradient, hue slider and hex input.
 */
function ColorPicker({ value, onChange, onConfirm, onCancel, mixed, label, className }: ColorPickerProps) {
  const { t } = useTranslation()
  const confirmMode = !!onConfirm
  const swatchRef = useRef<HTMLButtonElement>(null)
  const popoverRef = useRef<HTMLDivElement>(null)
  const inputRef = useRef<HTMLInputElement>(null)
  const keyboardOpen = useRef(false)
  const confirmed = useRef(false)
  const discarding = useRef(false)
  const gradientRef = useRef<HTMLDivElement>(null)
  const hueRef = useRef<HTMLDivElement>(null)

  const [open, setOpen] = useState(false)
  const [popoverPos, setPopoverPos] = useState({ top: 0, left: 0 })
  const [textValue, setTextValue] = useState<string>(() => (normalizeHex(value) ?? value).toUpperCase())
  const [hsv, setHsv] = useState<[number, number, number]>(() => hexToHsv(value))

  // Only live controls follow external updates. Drafts start fresh in openPicker.
  useEffect(() => {
    if (confirmMode) return
    const norm = normalizeHex(value)
    if (norm) {
      setTextValue(norm)
      setHsv(hexToHsv(norm))
    }
  }, [confirmMode, value])

  // A disappearing editor cancels its preview just like an explicit dismissal.
  const discardPreview = useEffectEvent(() => {
    if (confirmMode && !confirmed.current) onCancel?.()
  })
  useEffect(() => {
    if (!open) return
    function handle(e: MouseEvent) {
      if (
        popoverRef.current &&
        !popoverRef.current.contains(e.target as Node) &&
        swatchRef.current &&
        !swatchRef.current.contains(e.target as Node)
      ) {
        // The popover can disappear before the browser dispatches blur.
        if (!confirmMode) inputRef.current?.blur()
        setOpen(false)
      }
    }
    document.addEventListener('mousedown', handle)
    return () => {
      document.removeEventListener('mousedown', handle)
      discardPreview()
    }
  }, [open])

  useEffect(() => {
    if (open && keyboardOpen.current) inputRef.current?.focus()
  }, [open])

  function openPicker(fromKeyboard: boolean) {
    if (open) {
      setOpen(false)
      return
    }
    if (!swatchRef.current) return
    const rect = swatchRef.current.getBoundingClientRect()
    const popW = GW + 16
    const popH = GH + 12 + 16 + 32 + 24 // gradient + hue + hex + padding
    let left = rect.left
    if (left + popW > window.innerWidth - 8) left = window.innerWidth - popW - 8
    let top = rect.bottom + 4
    if (top + popH > window.innerHeight - 8) top = rect.top - popH - 4
    setPopoverPos({ top, left })
    keyboardOpen.current = fromKeyboard
    discarding.current = false
    confirmed.current = false
    setTextValue(mixed ? '' : (normalizeHex(value) ?? value))
    setHsv(hexToHsv(value))
    setOpen(true)
  }

  function emit(h: number, s: number, v: number) {
    const hex = hsvToHex(h, s, v)
    setTextValue(hex)
    onChange(hex)
  }

  function handleGradientPointer(e: React.PointerEvent<HTMLDivElement>) {
    if (e.buttons === 0 && e.type !== 'pointerdown') return
    const rect = gradientRef.current!.getBoundingClientRect()
    const s = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width))
    const v = Math.max(0, Math.min(1, 1 - (e.clientY - rect.top) / rect.height))
    const next: [number, number, number] = [hsv[0], s, v]
    setHsv(next)
    emit(...next)
  }

  function handleHuePointer(e: React.PointerEvent<HTMLDivElement>) {
    if (e.buttons === 0 && e.type !== 'pointerdown') return
    const rect = hueRef.current!.getBoundingClientRect()
    const h = Math.max(0, Math.min(360, ((e.clientX - rect.left) / rect.width) * 360))
    const next: [number, number, number] = [h, hsv[1], hsv[2]]
    setHsv(next)
    emit(...next)
  }

  function handleTextChange(e: React.ChangeEvent<HTMLInputElement>) {
    const raw = e.target.value
    setTextValue(raw)
    // #RGB is also the prefix of #RRGGBB. Expand it only when editing ends.
    if (SHORT_HEX.test(raw.trim())) return
    const norm = normalizeHex(raw)
    if (norm) {
      setHsv(hexToHsv(norm))
      onChange(norm)
    }
  }

  function handleTextBlur() {
    if (discarding.current || confirmed.current) return
    const norm = normalizeHex(textValue)
    if (!norm && confirmMode) return
    setTextValue(norm ?? normalizeHex(value) ?? value)
    if (norm && SHORT_HEX.test(textValue.trim())) {
      setHsv(hexToHsv(norm))
      onChange(norm)
    }
  }

  const draft = normalizeHex(textValue)
  function closePicker() {
    setOpen(false)
    if (popoverRef.current?.contains(document.activeElement)) swatchRef.current?.focus()
  }

  function save() {
    if (!draft) return
    confirmed.current = true
    onConfirm?.(draft)
    closePicker()
  }

  // The dialog's focus trap cannot see controls rendered in this portal.
  // Move through them locally and return to the swatch at either end.
  function handleTab(event: React.KeyboardEvent) {
    if (event.target === swatchRef.current && !event.shiftKey) {
      event.preventDefault()
      event.stopPropagation()
      inputRef.current?.focus()
      return
    }
    const controls = Array.from(
      popoverRef.current?.querySelectorAll<HTMLElement>('input:not(:disabled),button:not(:disabled)') ?? [],
    )
    const index = controls.findIndex(control => control === event.target)
    if (index < 0) return
    event.preventDefault()
    event.stopPropagation()
    const next = controls[index + (event.shiftKey ? -1 : 1)]
    if (next) next.focus()
    else closePicker()
  }

  const [h, s, v] = hsv
  const hueColor = hsvToHex(h, 1, 1)

  return (
    <div
      className={`inline-flex${className ? ` ${className}` : ''}`}
      onKeyDown={event => {
        if (!open) return
        if (event.key === 'Tab') {
          handleTab(event)
          return
        }
        if (event.key !== 'Escape') return
        event.stopPropagation()
        discarding.current = true
        setOpen(false)
        swatchRef.current?.focus()
      }}
    >
      {/* Swatch — only visible element in normal view */}
      <button
        ref={swatchRef}
        type="button"
        onClick={event => openPicker(event.detail === 0)}
        className="w-7 h-6 rounded border border-neutral-300 dark:border-neutral-600 cursor-pointer flex-shrink-0"
        style={{ backgroundColor: value }}
        title={value}
        aria-label={label && `${label}: ${value}`}
        aria-expanded={open}
      />

      {open &&
        createPortal(
          <div
            ref={popoverRef}
            style={{ position: 'fixed', top: popoverPos.top, left: popoverPos.left, zIndex: 9999 }}
            className="rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 shadow-xl p-2 space-y-2"
            // The focus stays where it is, so that Escape closes the picker and not what lies below it.
            onMouseDown={event => {
              if (event.target !== inputRef.current) event.preventDefault()
            }}
          >
            {/* Saturation / Value gradient */}
            <div
              ref={gradientRef}
              style={{
                width: GW,
                height: GH,
                background: hueColor,
                position: 'relative',
                borderRadius: 4,
                cursor: 'crosshair',
                userSelect: 'none',
                touchAction: 'none',
              }}
              onPointerDown={e => {
                e.currentTarget.setPointerCapture(e.pointerId)
                handleGradientPointer(e)
              }}
              onPointerMove={handleGradientPointer}
            >
              <div
                style={{
                  position: 'absolute',
                  inset: 0,
                  background: 'linear-gradient(to right, #fff, transparent)',
                  borderRadius: 4,
                }}
              />
              <div
                style={{
                  position: 'absolute',
                  inset: 0,
                  background: 'linear-gradient(to bottom, transparent, #000)',
                  borderRadius: 4,
                }}
              />
              {/* Crosshair cursor */}
              <div
                style={{
                  position: 'absolute',
                  left: `${s * 100}%`,
                  top: `${(1 - v) * 100}%`,
                  width: 12,
                  height: 12,
                  borderRadius: '50%',
                  border: '2px solid #fff',
                  boxShadow: '0 0 0 1px rgba(0,0,0,0.4)',
                  transform: 'translate(-50%,-50%)',
                  pointerEvents: 'none',
                }}
              />
            </div>

            {/* Hue slider */}
            <div
              ref={hueRef}
              style={{
                width: GW,
                height: 12,
                borderRadius: 6,
                background: 'linear-gradient(to right,#f00,#ff0,#0f0,#0ff,#00f,#f0f,#f00)',
                position: 'relative',
                cursor: 'pointer',
                userSelect: 'none',
                touchAction: 'none',
              }}
              onPointerDown={e => {
                e.currentTarget.setPointerCapture(e.pointerId)
                handleHuePointer(e)
              }}
              onPointerMove={handleHuePointer}
            >
              <div
                style={{
                  position: 'absolute',
                  left: `${(h / 360) * 100}%`,
                  top: '50%',
                  width: 14,
                  height: 14,
                  borderRadius: '50%',
                  border: '2px solid #fff',
                  boxShadow: '0 0 0 1px rgba(0,0,0,0.4)',
                  background: hueColor,
                  transform: 'translate(-50%,-50%)',
                  pointerEvents: 'none',
                }}
              />
            </div>

            {/* Hex input */}
            <input
              ref={inputRef}
              type="text"
              value={textValue}
              onChange={handleTextChange}
              aria-label={label ? `${label} (#RRGGBB)` : '#RRGGBB'}
              aria-invalid={textValue.length > 0 && !draft}
              onBlur={handleTextBlur}
              onKeyDown={e => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  handleTextBlur()
                  save()
                }
              }}
              maxLength={7}
              spellCheck={false}
              {...NO_DICTATION}
              className="w-full px-2 py-1 text-xs font-mono rounded border border-neutral-300 dark:border-neutral-600 bg-white dark:bg-neutral-900 text-neutral-800 dark:text-neutral-200 outline-none focus:border-accent-400 dark:focus:border-accent-DEFAULT uppercase"
              placeholder="#RRGGBB"
            />

            {/* Confirm mode: save/cancel buttons */}
            {confirmMode && (
              <div className="flex gap-2 pt-1">
                <button
                  type="button"
                  disabled={!draft}
                  onClick={save}
                  className="flex-1 py-1 text-xs rounded bg-accent-DEFAULT text-white font-medium hover:bg-accent-600 transition-colors cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
                >
                  {t('common.save')}
                </button>
                <button
                  type="button"
                  onClick={closePicker}
                  className="flex-1 py-1 text-xs rounded border border-neutral-300 dark:border-neutral-600 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors cursor-pointer"
                >
                  {t('common.cancel')}
                </button>
              </div>
            )}
          </div>,
          document.body,
        )}
    </div>
  )
}

export default memo(ColorPicker)
