import type { MouseEvent } from 'react'
import { ArrowLeftRight, Check, Pencil, Trash2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { MAX_LINE_POINTS } from './drawnLine'
import { BarButton, BarStatus, PointerText, SegmentEditorBar, type SegmentEditorBarActions } from './SegmentEditorBar'
import type { SegmentDrawing } from './useSegmentDrawing'

interface DrawModeBottomBarProps extends SegmentEditorBarActions {
  drawing: SegmentDrawing
  distanceKm: number
}

export function DrawModeBottomBar({ drawing, distanceKm, ...actions }: DrawModeBottomBarProps) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()

  const { line } = drawing
  const state = line.length === 0 ? 'empty' : drawing.drawing ? 'drawing' : 'editing'

  return (
    <SegmentEditorBar
      {...actions}
      canSave={drawing.path.coords.length >= 2}
      header={
        <BarStatus
          warning={drawing.full}
          aside={
            <>
              {t('segmentEditor.draw.points', { count: line.length })} · {formatDistance(distanceKm * 1000)}
            </>
          }
        >
          {drawing.full ? (
            t('segmentEditor.draw.hints.full', { max: MAX_LINE_POINTS })
          ) : (
            <PointerText
              mouse={t(`segmentEditor.draw.hints.${state}`)}
              touch={t(`segmentEditor.draw.touchHints.${state}`)}
            />
          )}
        </BarStatus>
      }
    >
      <DrawingTools drawing={drawing} />
    </SegmentEditorBar>
  )
}

export function DrawingTools({ drawing }: { drawing: SegmentDrawing }) {
  const { t } = useTranslation()
  const { line, selected, undoLabel, redoLabel } = drawing
  const step = (name: typeof undoLabel) => (name ? t(`segmentEditor.draw.steps.${name}`) : '')
  return (
    <>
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

      {!drawing.fixed && (
        <BarButton
          icon={<ArrowLeftRight />}
          label={t('segmentEditor.common.reverse')}
          title={t('segmentEditor.common.reverseDirection')}
          iconOnPhone
          onClick={drawing.reverse}
          disabled={line.length < 2}
        />
      )}

      <Divider />

      <BarButton
        icon={<X />}
        label={t('segmentEditor.draw.deletePoint')}
        onClick={() => selected && drawing.deletePoint(selected.id)}
        disabled={!selected}
      />

      <BarButton
        icon={<Trash2 />}
        label={t(drawing.fixed ? 'segmentEditor.draw.clearPiece' : 'segmentEditor.draw.clear')}
        title={t('segmentEditor.draw.clearTitle')}
        onClick={drawing.clear}
        disabled={line.length === 0}
      />
    </>
  )
}

/** Two buttons share one place here: the second click of a double click would press the other one. */
const once = (action: () => void) => (e: MouseEvent) => {
  if (e.detail <= 1) action()
}

function Divider() {
  return <div className="h-4 w-px shrink-0 compact:hidden bg-neutral-200 dark:bg-neutral-700" />
}
