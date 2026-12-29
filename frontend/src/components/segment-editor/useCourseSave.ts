import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { fetchSegment, updateSegmentCourse, type Segment } from '@/api/segments'
import { segmentLine } from '@/lib/segmentCourse'
import { useToast } from '@/lib/toast'
import { checkDraft } from './courseDraft'
import { measureCourse, type CoursePoint } from './measuredCourse'
import { editDetailValues } from './segmentEdits'
import {
  courseInvalidMessage,
  courseLockMessage,
  useSegmentChangeMutation,
  useSegmentConflictReload,
} from './useSegmentChangeMutation'

export function useCourseSave(initial: Segment, coords: CoursePoint[], onClose: () => void) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const [baseline, setBaseline] = useState(initial)
  const [submitted, setSubmitted] = useState<CoursePoint[]>()
  const [conflict, setConflict] = useState(false)
  const current = useMemo(() => measureCourse(segmentLine(baseline.track_geojson) ?? []), [baseline])
  const checked = useMemo(() => checkDraft(coords, current.coords), [coords, current])
  const reload = useSegmentConflictReload(() => fetchSegment(initial.id, { includeGeoJSON: true }), setBaseline)
  const mutation = useSegmentChangeMutation({
    segmentId: initial.id,
    getState: () => baseline.state,
    save: (id, payload) => updateSegmentCourse(id, coords, payload),
    closeQuestionOnZoneConfirm: false,
    keepDraftOnConflict: true,
    onConflict: () => {
      setConflict(true)
      void reload.reload()
    },
    onSuccess: () => {
      if (baseline.elevation_kind || Object.values(editDetailValues(baseline.segment_type_meta)).some(Boolean)) {
        addToast({ type: 'info', title: t('segmentEditor.course.review') })
      }
      onClose()
    },
  })
  const locked = !baseline.course_editable || !baseline.state || !current.coords.length
  const reason = checked.reason
  const failure = !mutation.question && submitted === coords ? mutation.errorText : null
  const error = locked
    ? courseLockMessage(baseline.course_locked_reason, t)
    : (courseInvalidMessage(reason, t) ?? failure)
  const canSave =
    checked.changed && !locked && !reason && !reload.reloading && !reload.reloadError && !mutation.isPending
  function save() {
    if (!canSave) return
    setSubmitted(coords)
    setConflict(false)
    mutation.submit({ state: baseline.state })
  }
  return { current, baseline, changed: checked.changed, mutation, conflict, reload, canSave, save, error }
}
