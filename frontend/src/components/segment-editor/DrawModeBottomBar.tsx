import type { MouseEvent } from 'react'
import { ArrowLeftRight, Check, Pencil, Trash2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { MAX_LINE_POINTS } from '@/lib/catmull-rom'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { BarButton, SegmentEditorBar, type SegmentEditorBarActions } from './SegmentEditorBar'
import type { SegmentDrawing } from './useSegmentDrawing'

interface DrawModeBottomBarProps extends SegmentEditorBarActions {
  drawing: SegmentDrawing
  distanceKm: number
}

export function DrawModeBottomBar({ drawing, distanceKm, ...actions }: DrawModeBottomBarProps) {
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
    <SegmentEditorBar
      {...actions}
      canSave={drawing.smooth.coords.length >= 2}
      header={
        <p
          role="status"
          className={cn(
            'pb-1.5 text-xs',
            drawing.full ? 'font-medium text-amber-700 dark:text-amber-400' : 'text-neutral-500 dark:text-neutral-400',
          )}
        >
          {hint}
        </p>
      }
    >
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
    </SegmentEditorBar>
  )
}

/** Two buttons share one place here: the second click of a double click would press the other one. */
const once = (action: () => void) => (e: MouseEvent) => {
  if (e.detail <= 1) action()
}

function Divider() {
  return <div className="h-4 w-px shrink-0 bg-neutral-200 dark:bg-neutral-700" />
}
