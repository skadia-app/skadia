import type { MouseEvent, ReactNode } from 'react'
import { ArrowLeftRight, Check, Pencil, Trash2, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { MAX_LINE_POINTS, type DrawTool } from './drawnLine'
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

  return (
    <SegmentEditorBar
      {...actions}
      canSave={drawing.path.coords.length >= 2}
      header={
        <BarStatus
          warning={isWarning(drawing)}
          aside={
            <>
              {t('segmentEditor.draw.points', { count: line.length })} · {formatDistance(distanceKm * 1000)}
            </>
          }
        >
          <DrawingHint drawing={drawing} />
        </BarStatus>
      }
    >
      <DrawingTools drawing={drawing} />
    </SegmentEditorBar>
  )
}

/** Whether the line has an end at which drawing can go on. */
const canGoOn = ({ full, fixed }: SegmentDrawing) => !full && !fixed?.to

/** Whether the hint says that something did not work. */
export const isWarning = ({ full, notice }: SegmentDrawing) => full || notice !== null

/** What a click or stroke does next, or why the line does not go on. */
export function DrawingHint({ drawing, whileDrawing }: { drawing: SegmentDrawing; whileDrawing?: ReactNode }) {
  const { t } = useTranslation()
  const { notice, full, tool } = drawing
  if (notice) {
    const key = notice === 'offLine' && canGoOn(drawing) ? 'offLineGoOn' : notice
    return t(`segmentEditor.draw.notices.${key}`, { max: MAX_LINE_POINTS })
  }
  if (full) {
    const key = tool === 'freehand' && !drawing.drawing ? 'fullFreehand' : 'full'
    return t(`segmentEditor.draw.hints.${key}`, { max: MAX_LINE_POINTS })
  }
  if (drawing.drawing && whileDrawing) return whileDrawing
  const state = drawing.line.length === 0 ? 'empty' : drawing.drawing ? 'drawing' : 'editing'
  const key = tool === 'freehand' ? (`freehand.${state}` as const) : state
  return <PointerText mouse={t(`segmentEditor.draw.hints.${key}`)} touch={t(`segmentEditor.draw.touchHints.${key}`)} />
}

const TOOLS: DrawTool[] = ['points', 'freehand']

function ToolSwitch({ drawing: { tool, setTool } }: { drawing: SegmentDrawing }) {
  const { t } = useTranslation()
  return (
    <div
      role="group"
      aria-label={t('segmentEditor.draw.tool.label')}
      className="flex shrink-0 overflow-hidden rounded-md border border-neutral-200 text-xs dark:border-neutral-700"
    >
      {TOOLS.map(name => (
        <button
          key={name}
          type="button"
          aria-pressed={tool === name}
          onClick={() => setTool(name)}
          className={cn(
            'h-7.5 cursor-pointer px-2.5 transition-colors',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT',
            tool === name
              ? 'bg-accent-DEFAULT text-white focus-visible:ring-white'
              : 'text-neutral-600 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800',
          )}
        >
          {t(`segmentEditor.draw.tool.${name}`)}
        </button>
      ))}
    </div>
  )
}

export function DrawingTools({ drawing }: { drawing: SegmentDrawing }) {
  const { t } = useTranslation()
  const { line, selected, undoLabel, redoLabel } = drawing
  const step = (name: typeof undoLabel) => (name ? t(`segmentEditor.draw.steps.${name}`) : '')
  return (
    <>
      <ToolSwitch drawing={drawing} />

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
