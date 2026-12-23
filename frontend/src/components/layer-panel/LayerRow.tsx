import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { LayerNote } from './LayerNote'
import { rowDragHandlers, type RowDragProps } from './useLayerDrag'

function DragHandle({ dragging }: { dragging?: boolean }) {
  return (
    <span
      className={`flex-shrink-0 text-neutral-300 dark:text-neutral-600 group-hover:text-neutral-500 dark:group-hover:text-neutral-400 transition-colors ${
        dragging ? 'cursor-grabbing' : 'cursor-grab'
      }`}
      aria-hidden="true"
    >
      <svg className="w-3 h-4" viewBox="0 0 8 14" fill="currentColor">
        <circle cx="2" cy="2" r="1.2" />
        <circle cx="6" cy="2" r="1.2" />
        <circle cx="2" cy="7" r="1.2" />
        <circle cx="6" cy="7" r="1.2" />
        <circle cx="2" cy="12" r="1.2" />
        <circle cx="6" cy="12" r="1.2" />
      </svg>
    </span>
  )
}

function ColorDot({ className }: { className?: string }) {
  return <span aria-hidden="true" className={`flex-shrink-0 w-2 h-2 rounded-full ${className ?? 'bg-transparent'}`} />
}

function Chevron({ expanded }: { expanded: boolean }) {
  return (
    <svg
      className={`w-3 h-3 transition-transform ${expanded ? '' : '-rotate-90'}`}
      viewBox="0 0 20 20"
      fill="currentColor"
    >
      <path
        fillRule="evenodd"
        d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
        clipRule="evenodd"
      />
    </svg>
  )
}

function OptionsButton({ expanded, onToggle }: { expanded: boolean; onToggle: () => void }) {
  const { t } = useTranslation()
  return (
    <button
      onClick={onToggle}
      aria-label={expanded ? t('map.layers.collapseOptions') : t('map.layers.expandOptions')}
      aria-expanded={expanded}
      className="p-1 rounded text-neutral-400 hover:text-neutral-700 hover:bg-neutral-200/70 dark:hover:bg-neutral-700/60 cursor-pointer"
    >
      <Chevron expanded={expanded} />
    </button>
  )
}

export function OpacityRow({
  value,
  onChange,
  onCommit,
  labelId,
  disabled,
}: {
  value: number
  /** Fires on every drag step — keep this cheap (local state + cache write).
   *  Network PATCH must NOT happen here; otherwise rapid drags spam the
   *  backend rate limiter, the resulting 429s rollback the cache and the
   *  controlled slider snaps back mid-drag. */
  onChange: (v: number) => void
  /** Fires once when the user releases the slider (pointer-up, key-up, blur).
   *  This is where the actual PATCH belongs. If omitted, onChange handles
   *  everything — used by rows that don't need separate live/commit. */
  onCommit?: (v: number) => void
  labelId: string
  disabled?: boolean
}) {
  const { t } = useTranslation()
  return (
    <div className="flex items-center gap-2 pl-7 pr-2 py-1 text-[10px] text-neutral-500 dark:text-neutral-400">
      <span id={labelId} className="whitespace-nowrap">
        {t('map.layers.opacity')}
      </span>
      <input
        type="range"
        min={0}
        max={100}
        step={5}
        value={value}
        disabled={disabled}
        aria-labelledby={labelId}
        aria-valuetext={`${value}%`}
        onChange={e => onChange(Number(e.target.value))}
        onPointerUp={onCommit ? e => onCommit(Number((e.target as HTMLInputElement).value)) : undefined}
        onKeyUp={onCommit ? e => onCommit(Number((e.target as HTMLInputElement).value)) : undefined}
        onBlur={onCommit ? e => onCommit(Number((e.target as HTMLInputElement).value)) : undefined}
        className="flex-1 h-1 accent-accent-DEFAULT cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
      />
      <span className="w-7 text-right tabular-nums">{value}%</span>
    </div>
  )
}

export function LayerCheckbox({
  checked,
  onChange,
  disabled,
}: {
  checked: boolean
  onChange: (checked: boolean) => void
  disabled?: boolean
}) {
  return (
    <input
      type="checkbox"
      checked={checked}
      onChange={e => onChange(e.target.checked)}
      className="w-3.5 h-3.5 rounded border-neutral-300 dark:border-neutral-600 accent-accent-DEFAULT cursor-pointer"
      disabled={disabled}
    />
  )
}

function rowClasses(drag: RowDragProps | undefined): string {
  return [
    'group flex items-center gap-2 pl-2 pr-2 py-1.5 rounded hover:bg-neutral-100 dark:hover:bg-neutral-700/40',
    drag ? 'relative transition-colors' : '',
    drag?.isDragging ? 'opacity-40' : '',
    drag?.isOver && !drag.isDragging
      ? 'before:absolute before:inset-x-1 before:top-0 before:h-px before:bg-accent-DEFAULT'
      : '',
  ].join(' ')
}

/** The line every layer has in the list. */
export function LayerRow({
  drag,
  dot,
  checked,
  onChange,
  label,
  mark,
  opacity,
  expanded = false,
  onToggleOptions,
  tooFarOut = false,
}: {
  /** Missing for layers that cannot be dragged. */
  drag?: RowDragProps
  /** Class with the colour of the dot. */
  dot?: string
  checked: boolean
  onChange: (checked: boolean) => void
  label: ReactNode
  /** Stands behind the label. */
  mark?: ReactNode
  /** In percent. */
  opacity?: number
  expanded?: boolean
  /** Missing for layers without options. */
  onToggleOptions?: () => void
  /** The layer shows nothing until the map is closer. */
  tooFarOut?: boolean
}) {
  const { t } = useTranslation()
  return (
    <>
      <div className={rowClasses(drag)} {...(drag && rowDragHandlers(drag))}>
        {drag ? <DragHandle dragging={drag.isDragging} /> : <span className="w-3 flex-shrink-0" aria-hidden="true" />}
        <ColorDot className={dot} />
        <label className="flex items-center gap-2 text-xs cursor-pointer flex-1 min-w-0">
          <LayerCheckbox checked={checked} onChange={onChange} />
          <span className="truncate text-neutral-700 dark:text-neutral-200">{label}</span>
        </label>
        {mark}
        {opacity !== undefined && (
          <span className="text-[10px] text-neutral-400 tabular-nums w-7 text-right">{opacity}%</span>
        )}
        {onToggleOptions && <OptionsButton expanded={expanded} onToggle={onToggleOptions} />}
      </div>
      {checked && tooFarOut && (
        <LayerNote>
          <p className="pb-1">{t('map.layers.zoomIn')}</p>
        </LayerNote>
      )}
    </>
  )
}
