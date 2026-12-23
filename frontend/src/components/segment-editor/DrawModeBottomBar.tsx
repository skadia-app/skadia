import type { MouseEvent, ReactNode } from 'react'
import { ArrowLeftRight, Check, Pencil, Trash2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { MAX_LINE_POINTS } from '@/lib/catmull-rom'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import type { SegmentDrawing } from './useSegmentDrawing'

interface DrawModeBottomBarProps {
  drawing: SegmentDrawing
  distanceKm: number
  onSave: () => void
}

export function DrawModeBottomBar({ drawing, distanceKm, onSave }: DrawModeBottomBarProps) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const { line, selected, undoLabel, redoLabel } = drawing

  const hint = drawing.full
    ? t('segmentEditor.draw.hints.full', { max: MAX_LINE_POINTS })
    : line.length === 0
      ? t('segmentEditor.draw.hints.empty')
      : drawing.drawing
        ? t('segmentEditor.draw.hints.drawing')
        : t('segmentEditor.draw.hints.editing')
  const step = (name: typeof undoLabel) => (name ? t(`segmentEditor.draw.steps.${name}`) : '')

  return (
    <div className="border-t border-neutral-200 dark:border-neutral-800 bg-neutral-50 dark:bg-neutral-900 px-3 py-2">
      <p
        role="status"
        className={cn(
          'pb-1.5 text-xs',
          drawing.full ? 'font-medium text-amber-700 dark:text-amber-400' : 'text-neutral-500 dark:text-neutral-400',
        )}
      >
        {hint}
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <span className="shrink-0 text-xs tabular-nums text-neutral-600 dark:text-neutral-300">
          {t('segmentEditor.draw.points', { count: line.length })} · {formatDistance(distanceKm * 1000)}
        </span>

        <UndoRedoButtons
          onUndo={drawing.undo}
          onRedo={drawing.redo}
          canUndo={drawing.canUndo}
          canRedo={drawing.canRedo}
          undoText={
            undoLabel ? t('segmentEditor.draw.undoStep', { step: step(undoLabel) }) : t('segmentEditor.draw.undo')
          }
          redoText={
            redoLabel ? t('segmentEditor.draw.redoStep', { step: step(redoLabel) }) : t('segmentEditor.draw.redo')
          }
        />

        {drawing.drawing ? (
          <BarButton
            icon={<Check />}
            label={t('segmentEditor.draw.finish')}
            otherLabel={t('segmentEditor.draw.continue')}
            onClick={once(drawing.finishDrawing)}
            disabled={line.length === 0}
          />
        ) : (
          <BarButton
            icon={<Pencil />}
            label={t('segmentEditor.draw.continue')}
            otherLabel={t('segmentEditor.draw.finish')}
            onClick={once(drawing.continueDrawing)}
            disabled={drawing.full}
          />
        )}

        <Divider />

        <fieldset className="flex items-center gap-2" disabled={!selected}>
          <legend className="sr-only">{t('segmentEditor.draw.selectedPoint')}</legend>
          <div className="flex h-8 rounded-md border border-neutral-200 dark:border-neutral-700">
            {([false, true] as const).map(corner => (
              <button
                key={String(corner)}
                type="button"
                aria-pressed={selected !== null && selected.corner === corner}
                title={corner ? t('segmentEditor.draw.cornerTitle') : t('segmentEditor.draw.roundTitle')}
                onClick={() => selected && drawing.setPointCorner(selected.id, corner)}
                className={cn(
                  'h-full px-2 text-xs transition-colors first:rounded-l-md last:rounded-r-md disabled:opacity-40',
                  'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
                  selected?.corner === corner
                    ? 'bg-neutral-700 text-white dark:bg-neutral-200 dark:text-neutral-900'
                    : 'bg-white text-neutral-600 enabled:hover:bg-neutral-100 dark:bg-neutral-800 dark:text-neutral-300 dark:enabled:hover:bg-neutral-700',
                )}
              >
                {corner ? t('segmentEditor.draw.corner') : t('segmentEditor.draw.round')}
              </button>
            ))}
          </div>
          <BarButton
            icon={<X />}
            label={t('segmentEditor.draw.deletePoint')}
            onClick={() => selected && drawing.deletePoint(selected.id)}
            disabled={!selected}
          />
        </fieldset>

        <Divider />

        <BarButton
          icon={<ArrowLeftRight />}
          label={t('segmentEditor.common.reverse')}
          title={t('segmentEditor.common.reverseDirection')}
          onClick={drawing.reverse}
          disabled={line.length < 2}
        />
        <BarButton
          icon={<Trash2 />}
          label={t('segmentEditor.draw.clearTitle')}
          onClick={drawing.clear}
          disabled={line.length === 0}
        />

        <button
          type="button"
          onClick={onSave}
          disabled={drawing.smooth.coords.length < 2}
          className={cn(
            'ml-auto h-8 rounded-md px-3 text-xs font-medium text-white transition-colors shadow-sm',
            'bg-accent-DEFAULT hover:bg-accent-600',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT focus-visible:ring-offset-1',
            'disabled:pointer-events-none disabled:opacity-40',
          )}
        >
          {t('common.save')}
        </button>
      </div>
    </div>
  )
}

/** Two buttons share one place here: the second click of a double click would press the other one. */
const once = (action: () => void) => (e: MouseEvent) => {
  if (e.detail <= 1) action()
}

function Divider() {
  return <div className="h-4 w-px shrink-0 bg-neutral-200 dark:bg-neutral-700" />
}

interface BarButtonProps {
  icon: ReactNode
  label: string
  /** The label this place shows at other times. The button is wide enough for both, so its neighbours stay put. */
  otherLabel?: string
  title?: string
  onClick: (e: MouseEvent) => void
  disabled: boolean
}

function BarButton({ icon, label, otherLabel, title = label, onClick, disabled }: BarButtonProps) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      title={title}
      className={cn(
        'flex h-8 items-center gap-1.5 rounded-md px-2 text-xs [&>svg]:size-3.5',
        'bg-neutral-100 dark:bg-neutral-800 text-neutral-600 dark:text-neutral-300',
        'border border-neutral-200 dark:border-neutral-700',
        'transition-colors hover:bg-neutral-200 dark:hover:bg-neutral-700 hover:text-neutral-900 dark:hover:text-white',
        'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT',
        'disabled:pointer-events-none disabled:opacity-40',
      )}
    >
      {icon}
      <span className="grid text-left">
        <span className="col-start-1 row-start-1">{label}</span>
        {otherLabel && (
          <span aria-hidden="true" className="invisible col-start-1 row-start-1">
            {otherLabel}
          </span>
        )}
      </span>
    </button>
  )
}
