import { useEffect, useRef, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { cn } from '@/lib/utils'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { CourseRide } from './CourseRide'
import type { CourseDraft } from './CourseEditor'
import type { PieceKind } from './courseDraft'
import { DrawingHint, DrawingTools, isWarning } from './DrawModeBottomBar'
import { DualRangeSlider } from './DualRangeSlider'
import { BarButton, PointerText, STATUS_WARNING } from './SegmentEditorBar'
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

function CourseTools({ draft, request }: Pick<Props, 'draft' | 'request'>) {
  const { t } = useTranslation()
  const { history, range, line, begin, extending, setExtending } = draft
  const id = request.baseline.source_activity_id
  if (typeof extending === 'string')
    return (
      <>
        <span className="text-sm">{t(`segmentEditor.course.${extending}`)}</span>
        <BarButton label={t('segmentEditor.ride.draw')} onClick={() => begin(extending)} />
        <BarButton
          label={t('segmentEditor.ride.source')}
          disabled={!id}
          onClick={() => {
            if (!id) return
            setExtending(false)
            draft.ride.extend(extending, id)
          }}
        />
        <BarButton label={t('common.cancel')} onClick={() => setExtending(false)} />
        {!id && <p className="text-sm">{t('segmentEditor.ride.missing')}</p>}
      </>
    )
  if (extending)
    return (
      <>
        <span className="text-sm">{t('segmentEditor.course.extend')}</span>
        <BarButton label={t('segmentEditor.course.start')} onClick={() => setExtending('start')} />
        <BarButton label={t('segmentEditor.course.end')} onClick={() => setExtending('end')} />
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

function PieceHint({ drawing, kind }: { drawing: CourseDraft['drawing']; kind: PieceKind }) {
  const { t } = useTranslation()
  return (
    <p className={cn('text-xs', isWarning(drawing) && STATUS_WARNING)} role="status">
      <DrawingHint
        drawing={drawing}
        whileDrawing={
          <>
            {t(`segmentEditor.course.${kind}Hint`)}{' '}
            {drawing.tool === 'freehand' && (
              <PointerText
                mouse={t('segmentEditor.course.freehandHint')}
                touch={t('segmentEditor.course.freehandTouchHint')}
              />
            )}
          </>
        }
      />
    </p>
  )
}

function mainAction({ piece, ride, takeRide, canApply, apply, extending }: CourseDraft, request: Props['request']) {
  if (ride.open) return { enabled: ride.canApply, run: takeRide }
  if (piece) return { enabled: canApply, run: apply }
  return { enabled: !extending && request.canSave, run: request.save }
}

function CourseLength({ draft: { ride, preview, piece, drawing }, request }: Pick<Props, 'draft' | 'request'>) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  if (ride.listing) return null
  const length = preview.lengthM + (ride.extension?.piece?.lengthM ?? 0)
  const delta = length - request.current.lengthM
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 text-sm tabular-nums">
      <span>
        {formatDistanceCompact(request.current.lengthM, 2)} → <strong>{formatDistanceCompact(length, 2)}</strong> (
        {delta > 0 ? '+' : ''}
        {formatDistanceCompact(delta, 2)})
      </span>
      {piece && <span className="text-xs">{t('segmentEditor.draw.points', { count: drawing.line.length })}</span>}
    </div>
  )
}

export function CourseBar({ draft, request, addCenter, children }: Props) {
  const { t } = useTranslation()
  const { piece, drawing, active, ride } = draft
  const { enabled, run } = mainAction(draft, request)
  const editing = !!piece || ride.open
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
      <CourseLength draft={draft} request={request} />
      <div ref={tools} className="min-h-0 space-y-2 overflow-y-auto p-1">
        {children}
        {!editing && request.error && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {request.error}
          </p>
        )}
        {ride.open ? (
          <CourseRide
            onDraw={() => {
              if (ride.sourceSide) {
                draft.begin(ride.sourceSide)
                ride.close()
              }
            }}
            ride={ride}
            segment={request.baseline}
            length={request.current.lengthM}
          />
        ) : (
          <>
            {piece ? <PieceHint drawing={drawing} kind={piece.kind} /> : <Selection draft={draft} />}
            <div className="flex flex-wrap items-center gap-2">
              {piece ? (
                <>
                  <DrawingTools drawing={drawing} />
                  {drawing.drawing && (
                    <BarButton label={t('segmentEditor.course.center')} onClick={addCenter} disabled={drawing.full} />
                  )}
                </>
              ) : (
                <CourseTools draft={draft} request={request} />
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
          hidden={ride.listing}
          key={editing ? 'apply' : 'save'}
          ref={action}
          disabled={!enabled}
          onClick={event => {
            if (event.detail > 1) return
            run()
          }}
          className="rounded-lg bg-accent-DEFAULT px-4 py-1.5 text-sm font-medium text-white hover:bg-accent-600 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT disabled:opacity-50"
        >
          {editing ? t('segmentEditor.course.apply') : t('common.save')}
        </button>
      </div>
    </div>
  )
}
