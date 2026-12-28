import { useEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { MAX_LINE_POINTS } from '@/lib/catmull-rom'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { CourseRide } from './CourseRide'
import type { CourseDraft } from './CourseEditor'
import { DrawingTools } from './DrawModeBottomBar'
import { DualRangeSlider } from './DualRangeSlider'
import { BarButton } from './SegmentEditorBar'
import type { useCourseSave } from './useCourseSave'

interface Props {
  draft: CourseDraft
  request: ReturnType<typeof useCourseSave>
  addCenter: () => void
  children: ReactNode
}

function Selection({ draft }: Pick<Props, 'draft'>) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { range, line, move, active, select } = draft
  const showKeys = useMediaQuery('(any-hover: hover)')
  const mark = t(`segmentEditor.course.${active}`)
  const format = (m: number) => formatDistanceCompact(m, 2)
  return (
    <>
      <div className="flex items-center gap-6 text-xs tabular-nums">
        <span className="min-w-14">{format(range[0])}</span>
        <DualRangeSlider
          max={line.lengthM}
          range={range}
          onMove={move}
          metres={{ active, format, cancelDrag: draft.cancelSlider }}
        />
        <span className="min-w-14 text-right">{format(range[1])}</span>
      </div>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <BarButton
          label={t('segmentEditor.course.switch')}
          onClick={() => select(active === 'start' ? 'end' : 'start')}
        />
        <span className="text-xs text-neutral-600 dark:text-neutral-300" role="status">
          {showKeys ? t('segmentEditor.course.hint', { mark }) : mark}
        </span>
      </div>
    </>
  )
}

function CourseTools({ draft }: Pick<Props, 'draft'>) {
  const { t } = useTranslation()
  const { history, range, line, begin, extending, setExtending } = draft
  if (extending)
    return (
      <>
        <span className="text-sm">{t('segmentEditor.course.extend')}</span>
        <BarButton label={t('segmentEditor.course.start')} onClick={() => begin('start')} />
        <BarButton label={t('segmentEditor.course.end')} onClick={() => begin('end')} />
        <BarButton label={t('common.cancel')} onClick={() => setExtending(false)} />
      </>
    )
  const empty = range[0] === range[1]
  return (
    <>
      <UndoRedoButtons
        onUndo={history.undo}
        onRedo={history.redo}
        canUndo={history.canUndo}
        canRedo={history.canRedo}
        undoText={t('segmentEditor.draw.undo')}
        redoText={t('segmentEditor.draw.redo')}
      />
      <BarButton label={t('segmentEditor.course.redraw')} onClick={() => begin('redraw')} disabled={empty} />
      <BarButton
        label={t('segmentEditor.course.trim')}
        onClick={draft.trim}
        disabled={empty || (range[0] === 0 && range[1] === line.lengthM)}
      />
      <BarButton label={t('segmentEditor.course.extend')} onClick={() => setExtending(true)} />
      <BarButton label={t('segmentEditor.ride.take')} onClick={draft.ride.start} />
    </>
  )
}

function DrawingHint({ draft: { drawing, piece } }: Pick<Props, 'draft'>) {
  const { t } = useTranslation()
  if (!piece) return null
  const hint = drawing.full
    ? t('segmentEditor.draw.hints.full', { max: MAX_LINE_POINTS })
    : drawing.drawing
      ? t(`segmentEditor.course.${piece.kind}Hint`)
      : t('segmentEditor.draw.hints.editing')
  return (
    <p className="text-xs" role="status">
      {hint}
    </p>
  )
}

export function CourseBar({ draft, request, addCenter, children }: Props) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { piece, drawing, preview, active, ride } = draft
  const editing = !!piece || ride.open
  const delta = preview.lengthM - request.current.lengthM
  const action = useRef<HTMLButtonElement>(null)
  const waiting = !!request.mutation.question || request.mutation.isPending
  const wasWaiting = useRef(false)
  const tools = useRef<HTMLDivElement>(null)
  const wasDrawing = useRef(false)
  useEffect(() => {
    if (wasDrawing.current && !editing) {
      const [start, end] = tools.current?.querySelectorAll<HTMLElement>('[role=slider]') ?? []
      ;(active === 'start' ? start : end)?.focus()
    }
    wasDrawing.current = editing
  }, [editing, active])
  useEffect(() => {
    if (wasWaiting.current && !waiting && !request.conflict) action.current?.focus()
    wasWaiting.current = waiting
  }, [waiting, request.conflict])
  return (
    <div className="flex min-h-0 flex-col gap-2 border-t border-neutral-200 bg-neutral-50 px-3 py-2 dark:border-neutral-800 dark:bg-neutral-900 low:border-l low:border-t-0">
      <div className="flex flex-wrap items-center justify-between gap-2 text-sm tabular-nums">
        <span>
          {formatDistanceCompact(request.current.lengthM, 2)} →{' '}
          <strong>{formatDistanceCompact(preview.lengthM, 2)}</strong> ({delta > 0 ? '+' : ''}
          {formatDistanceCompact(delta, 2)})
        </span>
        {piece && <span className="text-xs">{t('segmentEditor.draw.points', { count: drawing.line.length })}</span>}
      </div>
      <div ref={tools} className="min-h-0 space-y-2 overflow-y-auto p-1">
        {children}
        {!editing && request.error && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {request.error}
          </p>
        )}
        {ride.open ? (
          <CourseRide ride={ride} segment={request.baseline} length={request.current.lengthM} />
        ) : (
          <>
            {piece ? <DrawingHint draft={draft} /> : <Selection draft={draft} />}
            <div className="flex flex-wrap items-center gap-2">
              {piece ? (
                <>
                  <DrawingTools drawing={drawing} />
                  {drawing.drawing && (
                    <BarButton label={t('segmentEditor.course.center')} onClick={addCenter} disabled={drawing.full} />
                  )}
                </>
              ) : (
                <CourseTools draft={draft} />
              )}
            </div>
          </>
        )}
      </div>
      <div className="flex items-center justify-end gap-2">
        {ride.open && <BarButton label={t('common.cancel')} onClick={ride.cancel} />}
        {piece && <BarButton label={t('common.cancel')} onClick={draft.cancel} />}
        <button
          type="button"
          key={editing ? 'apply' : 'save'}
          ref={action}
          disabled={
            ride.open
              ? !ride.preview || ride.preview.coords.length < 2
              : piece
                ? !draft.canApply
                : draft.extending || !request.canSave
          }
          onClick={event => {
            if (event.detail > 1) return
            if (ride.open) draft.takeRide()
            else if (piece) draft.apply()
            else request.save()
          }}
          className="rounded-lg bg-accent-DEFAULT px-4 py-1.5 text-sm font-medium text-white hover:bg-accent-600 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50"
        >
          {editing ? t('segmentEditor.course.apply') : t('common.save')}
        </button>
      </div>
    </div>
  )
}
