import { useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import type { Segment } from '@/api/segments'
import ConfirmModal from '@/components/ConfirmModal'
import GeoSearch from '@/components/map/GeoSearch'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import { useDiscardQuestion } from '@/hooks/useDiscardQuestion'
import { useEditHistory } from '@/hooks/useEditHistory'
import { useUndoShortcuts } from '@/hooks/useUndoShortcuts'
import { segmentLine } from '@/lib/segmentCourse'
import { ConflictNoticeBanner } from './ConflictNoticeBanner'
import { CourseBar } from './CourseBar'
import { joinAround, joinPiece, pieceRange, startPiece, type CoursePiece, type PieceKind } from './courseDraft'
import { courseSlice, measureCourse, moveMark, type CoursePoint, type CourseRange, type Mark } from './measuredCourse'
import { SegmentMutationQuestion } from './SegmentChangeQuestion'
import { applyExtension } from './rideCourse'
import { editDefaults } from './segmentEdits'
import { SegmentEditorToolbar } from './SegmentEditorToolbar'
import { useCourseMap } from './useCourseMap'
import { useCourseRide } from './useCourseRide'
import { useCourseSave } from './useCourseSave'
import { isTextField } from './useSegmentDismissal'
import { useSegmentDrawing } from './useSegmentDrawing'
import { useSegmentDrawingKeys, useSegmentDrawingMap } from './useSegmentDrawingMap'
import { useSegmentEditorMap } from './useSegmentEditorMap'

interface Props {
  segment: Segment
  onClose: () => void
}

export function CourseEditor({ segment, onClose }: Props) {
  const { t } = useTranslation()
  const points = useMemo(() => segmentLine(segment.track_geojson)?.map(([x, y]): CoursePoint => [x, y]), [segment])
  if (!points)
    return (
      <ConfirmModal
        title={t('segmentEditor.titles.course')}
        message={t('segmentEditor.validation.coordinates')}
        onClose={onClose}
        onConfirm={onClose}
        confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
      />
    )
  return <Editor key={segment.id} segment={segment} points={points} onClose={onClose} />
}

function useDraft(points: CoursePoint[], segmentID: string) {
  const history = useEditHistory<{ coords: CoursePoint[]; range?: CourseRange }, PieceKind | 'trim' | 'ride'>(
    () => ({ coords: points }),
    100,
  )
  const { coords, range: selection } = history.value
  const line = useMemo(() => measureCourse(coords), [coords])
  const ride = useCourseRide(segmentID, line)
  const range: CourseRange = selection ?? [0, line.lengthM]
  const cancelSlider = useRef<() => boolean>(null)
  const [active, select] = useState<Mark>('start')
  const [piece, setPiece] = useState<CoursePiece | null>(null)
  const [extending, setExtending] = useState<boolean | Mark>(false)
  const drawing = useSegmentDrawing(piece?.fixed)
  const preview = useMemo(
    () => (piece ? measureCourse(joinPiece(line, piece, drawing.path.coords)) : line),
    [piece, line, drawing.path],
  )
  const { moving } = drawing
  const aroundMoving = useMemo(
    () => (piece && moving ? joinAround(line, piece, moving.rest) : undefined),
    [piece, line, moving],
  )
  function move(mark: Mark, m: number) {
    const next = moveMark(range, mark, m, line.lengthM)
    select(mark)
    history.patch((value, revision) => (revision === history.revision ? { ...value, range: next } : value))
    return next
  }
  function begin(kind: PieceKind) {
    drawing.reset()
    setExtending(false)
    setPiece(startPiece(line, range, kind))
  }
  const canApply = piece?.kind === 'redraw' || drawing.path.coords.length > 1
  function apply() {
    if (!piece || !canApply) return
    if (preview.coords !== line.coords) {
      history.commit(
        { coords: preview.coords, range: pieceRange(line, piece, drawing.path.coords.length, preview) },
        piece.kind,
      )
    }
    setPiece(null)
  }
  function trim() {
    history.commit({ coords: courseSlice(line, range) }, 'trim')
  }
  return {
    history,
    ride,
    takeRide: () => {
      if (!ride.canApply) return
      if (ride.extension?.piece) history.commit(applyExtension(line, ride.extension.piece), ride.extension.side)
      else if (ride.preview) history.commit({ coords: ride.preview.coords }, 'ride')
      ride.close()
    },
    cancelSlider,
    line,
    range,
    // The editor itself sets the marks inside the course only together with a change of the course.
    partSelected: range[0] !== 0 || range[1] !== line.lengthM,
    active,
    select,
    move,
    piece,
    extending,
    setExtending,
    begin,
    apply,
    canApply,
    trim,
    cancel: () => setPiece(null),
    drawing,
    preview: ride.preview ?? preview,
    aroundMoving,
  }
}
export type CourseDraft = ReturnType<typeof useDraft>

function Editor({ segment, points, onClose }: Props & { points: CoursePoint[] }) {
  const { t } = useTranslation()
  const draft = useDraft(points, segment.id)
  const { history, line, drawing, piece, preview, ride } = draft
  const request = useCourseSave(segment, line.coords, onClose)
  const { current, baseline, mutation, conflict, reload } = request
  const unsaved = request.changed || draft.partSelected || !!piece || !!ride.picked || !!ride.extension
  const discard = useDiscardQuestion(unsaved, onClose)
  const blocked = !!mutation.question || mutation.isPending || discard.isAsking
  const initial = useMemo(() => measureCourse(points).mapCoords.map(([lng, lat]) => ({ lng, lat })), [points])
  const map = useSegmentEditorMap({ mode: 'course', trackPoints: initial })
  const workArea = useRef<HTMLDivElement>(null)
  const cancelMark = useCourseMap(
    map,
    current.coords,
    preview,
    piece || blocked ? null : ride.open ? ride.marks : draft,
    piece?.fixed,
    ride,
    draft.aroundMoving,
  )
  const { stepBack, nudgeSelected } = useSegmentDrawingMap(!!piece && !blocked, map, drawing)
  useSegmentDrawingKeys(!!piece && !blocked, drawing, nudgeSelected, workArea)
  const { undo, redo } = piece ? drawing : history
  useUndoShortcuts({ undo, redo, enabled: !blocked && !ride.open && !draft.extending })
  const cancelDrag = () => draft.cancelSlider.current?.() || cancelMark()
  const focus = useDialogFocus(() => {
    if (blocked || cancelDrag() || stepBack()) return
    if (ride.open) ride.back()
    else if (draft.extending) draft.setExtending(false)
    else if (!piece) discard.requestClose()
    else if (!drawing.line.length) draft.cancel()
  })
  return createPortal(
    <>
      <div
        role="dialog"
        aria-modal="true"
        aria-label={t('segmentEditor.titles.course')}
        onFocus={focus.handleFocus}
        ref={focus.panelRef}
        tabIndex={-1}
        onKeyDown={event => {
          // A key held down is still the same press.
          if (event.key === 'Escape' && event.repeat) return
          // A drag leaves the focus in the search field.
          if (event.key === 'Escape' && isTextField(event.target)) cancelDrag()
          else focus.handleKeyDown(event)
        }}
        inert={blocked}
        className="fixed inset-0 z-50 flex flex-col bg-white dark:bg-neutral-950 text-neutral-900 dark:text-neutral-100 compact:[&_button]:min-h-11 compact:[&_button]:min-w-11"
      >
        <SegmentEditorToolbar mode="course" map={map} onClose={discard.requestClose} />
        <div
          ref={workArea}
          className={`grid flex-1 min-h-0 grid-rows-[minmax(min(12rem,45%),1fr)_minmax(0,auto)] ${ride.listing ? '' : 'low:grid-cols-[minmax(0,1fr)_20rem] low:grid-rows-[minmax(0,1fr)]'}`}
        >
          <div className="relative min-h-0 min-w-0">
            <div className="h-full w-full" ref={map.mapContainerRef} />
            <div className="absolute left-1/2 top-3 z-10 -translate-x-1/2">
              <GeoSearch mapRef={map.mapRef} embedded />
            </div>
            {piece && drawing.drawing && (
              <span
                aria-hidden
                className="pointer-events-none absolute top-1/2 left-1/2 size-3 -translate-x-1/2 -translate-y-1/2 rounded-full border-2 border-accent-DEFAULT ring-1 ring-white"
              />
            )}
          </div>
          <CourseBar
            draft={draft}
            request={request}
            addCenter={() => {
              const center = map.mapRef.current?.getCenter()
              if (center) drawing.addPoint(center)
            }}
          >
            {conflict && (
              <ConflictNoticeBanner
                message={t('segmentEditor.course.conflict')}
                reloading={reload.reloading}
                reloadError={reload.reloadError}
                onRetry={() => void reload.reload()}
              />
            )}
          </CourseBar>
        </div>
      </div>
      <SegmentMutationQuestion mutation={mutation} segmentType={editDefaults(baseline).segType} />
      {discard.isAsking && (
        <ConfirmModal
          title={t('segmentEditor.discard.title')}
          message={t('segmentEditor.discard.message')}
          confirmLabel={t('segmentEditor.discard.confirm')}
          onClose={discard.keep}
          onConfirm={discard.discard}
        />
      )}
    </>,
    document.body,
  )
}
