import { RotateCw, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { fmtDuration } from '@/lib/format'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { lapColor, type LapCourse } from './lapEditing'
import { BarButton, BarStatus, PointerText, SegmentEditorBar, type SegmentEditorBarActions } from './SegmentEditorBar'

interface LapModeBottomBarProps extends SegmentEditorBarActions {
  course: LapCourse
}

export function LapModeBottomBar({ course, ...actions }: LapModeBottomBarProps) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const { finish, laps, reason, loading, failed } = course

  return (
    <SegmentEditorBar
      {...actions}
      canSave={course.track !== null}
      header={
        <>
          <BarStatus
            warning={failed || reason !== null}
            aside={
              course.lengthM !== null &&
              t('segmentEditor.lap.courseLength', { distance: formatDistance(course.lengthM) })
            }
          >
            {finish === null ? (
              <PointerText mouse={t('segmentEditor.lap.hint')} touch={t('segmentEditor.lap.touchHint')} />
            ) : loading ? (
              t('segmentEditor.lap.loading')
            ) : failed ? (
              t('segmentEditor.lap.failed')
            ) : reason ? (
              t(`segmentEditor.lap.reasons.${reason}`)
            ) : (
              t('segmentEditor.lap.detected', { count: laps.length })
            )}
          </BarStatus>
          {laps.length > 0 && (
            <ol className="flex flex-wrap gap-x-4 gap-y-1 pb-1.5 text-xs roomy:max-h-20 roomy:overflow-y-auto">
              {laps.map((lap, index) => (
                <li key={lap.started_at} className="flex items-center gap-1.5">
                  <span
                    aria-hidden="true"
                    className="size-2.5 rounded-full ring-1 ring-white"
                    style={{ backgroundColor: lapColor(index) }}
                  />
                  {t('segmentEditor.lap.number', { number: index + 1 })}
                  <span className="font-medium tabular-nums">{fmtDuration(lap.elapsed_time_s)}</span>
                </li>
              ))}
            </ol>
          )}
        </>
      }
    >
      <BarButton
        icon={<X />}
        label={t('segmentEditor.lap.removeFinish')}
        onClick={course.clearFinish}
        disabled={finish === null}
      />
      {failed && <BarButton icon={<RotateCw />} label={t('common.retry')} onClick={course.retry} />}
    </SegmentEditorBar>
  )
}
