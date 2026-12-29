import { fmtNumber } from '@/lib/format'
import { useId, useMemo, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { Eye, EyeOff, FileUp, Scan, X } from 'lucide-react'
import type { PlannedRoute } from '@/api/routes'
import type { GpxControls } from '@/hooks/useGpxPreview'
import { gpxStroke } from '@/lib/gpx/drawing'
import { limits, type GpxLine, type GpxNotice } from '@/lib/gpx/preview'
import type { GpxSelection } from '@/lib/gpx/selection'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { GpxImportActions, GpxResultLabel } from './GpxImportActions'
import { GpxProfile, GpxSketch } from './GpxPreviewCharts'
import { ModalHeader } from './ui/ModalHeader'
import { ModalShell } from './ui/ModalShell'
import { Spinner } from './ui/Spinner'

export const gpxButton =
  'flex items-center justify-center gap-1.5 rounded-lg border border-neutral-300 px-3 py-1.5 font-medium text-neutral-700 hover:bg-neutral-100 dark:border-neutral-600 dark:text-neutral-300 dark:hover:bg-neutral-800 cursor-pointer focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'
const iconButton =
  'shrink-0 rounded-lg p-2 cursor-pointer hover:bg-neutral-100 dark:hover:bg-neutral-800 focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

function Notices({ notices }: { notices: GpxNotice[] }) {
  const { t } = useTranslation()
  if (!notices.length) return null
  return (
    <details className="text-sm">
      <summary className="cursor-pointer font-medium">{t('gpx.notices', { count: notices.length })}</summary>
      <ul className="mt-1 max-h-36 list-disc overflow-auto overscroll-contain pl-5 text-xs">
        {notices.map(({ kind, source, segment, reason, count }, i) => (
          <li key={i}>
            <strong>
              {t(`gpx.${kind}`, { number: source })}{' '}
              {segment && kind === 'trk' && t('gpx.segment', { number: segment })}
            </strong>
            {' · '}
            {t(`gpx.notice.${reason}`, { count })}
          </li>
        ))}
      </ul>
    </details>
  )
}

function FileStatus({ controls }: { controls: GpxControls }) {
  const { t } = useTranslation()
  const { reading, problem, cancel } = controls
  if (!reading && !problem) return null
  const error = problem?.error
  const limit = error && error in limits ? limits[error as keyof typeof limits] : undefined
  const value = limit && (error === 'bytes' ? limit / 1024 ** 2 : error === 'distanceM' ? limit / 1000 : limit)
  return (
    <div className="flex items-start gap-2 rounded-lg border border-neutral-200 bg-white p-2 text-sm text-neutral-900 shadow-md dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100">
      {problem ? (
        <div role="alert" className="my-auto min-w-0 flex-1 text-red-700 dark:text-red-300">
          {t(`gpx.error.${problem.error}`, { limit: value ? fmtNumber(value) : undefined })}
          {'notices' in problem && problem.notices && <Notices notices={problem.notices} />}
        </div>
      ) : (
        <span role="status" className="my-auto flex flex-1 items-center gap-2">
          <Spinner />
          {t('gpx.reading')}
        </span>
      )}
      <button
        type="button"
        className={iconButton}
        onClick={cancel}
        aria-label={t(reading ? 'common.cancel' : 'common.close')}
      >
        <X size={17} aria-hidden />
      </button>
    </div>
  )
}

export function GpxInput({ controls }: { controls: GpxControls }) {
  return (
    <>
      <input {...controls.input} hidden />
      {!controls.open && (controls.reading || controls.problem) && (
        <div className="fixed top-16 left-1/2 z-[100] w-[min(26rem,94vw)] -translate-x-1/2">
          <FileStatus controls={controls} />
        </div>
      )}
    </>
  )
}

function Visibility({ visible, label, toggle }: { visible: boolean; label: string; toggle: () => void }) {
  const Icon = visible ? Eye : EyeOff
  return (
    <button
      type="button"
      className={iconButton}
      title={label}
      aria-label={label}
      aria-pressed={visible}
      onClick={toggle}
    >
      <Icon size={17} aria-hidden />
    </button>
  )
}

interface PreviewProps {
  controls: GpxControls
  selection: GpxSelection
  fitLine?: (id: number) => void
  onHoverFraction?: (fraction: number | null) => void
  onEditInPlanner?: (draft: PlannedRoute, selection: GpxSelection) => void
  actions?: ReactNode
}

function LineRow({ controls, selection, fitLine, line }: PreviewProps & { line: GpxLine }) {
  const { t } = useTranslation()
  const { formatDistance } = useUnitFormatters()
  const { id, part, parts, source, kind, distanceM } = line
  const focused = selection.focused === id
  const { color, dash } = gpxStroke(id)
  const name = line.name || selection.preview.metadataName
  const type = t(`gpx.${kind}`, { number: source })
  const label = t('gpx.course', { number: id + 1 })
  return (
    <li
      className={`flex items-center gap-1 rounded-lg px-1 ${focused ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15' : ''}`}
    >
      <input
        type="checkbox"
        className="size-4 shrink-0 cursor-pointer accent-accent-DEFAULT"
        aria-label={t('gpx.save.select', { label })}
        checked={selection.selected.has(id)}
        onChange={() => controls.change({ kind: 'select', id })}
      />
      <Visibility
        visible={selection.visible.has(id)}
        label={t('gpx.visible', { label })}
        toggle={() => controls.change({ kind: 'visibility', id })}
      />
      <button
        type="button"
        aria-pressed={focused}
        title={t('gpx.profile')}
        onClick={() => controls.change({ kind: 'focus', id })}
        className="min-w-0 flex-1 cursor-pointer rounded-lg py-2 text-left [overflow-wrap:anywhere] focus-visible:ring-2 focus-visible:ring-accent-DEFAULT"
      >
        <span className="flex items-center gap-2">
          <svg width="26" height="10" className="shrink-0" aria-hidden>
            <path
              d="M0 5H26"
              stroke={color}
              strokeWidth={focused ? 5 : 3}
              strokeDasharray={dash.map(v => v * 3).join(' ')}
            />
          </svg>
          <span className="font-medium">
            <bdi>{name || label}</bdi>
            {parts > 1 && <> · {t('gpx.part', { part, parts })}</>}
          </span>
        </span>
        <span className="text-xs text-neutral-600 dark:text-neutral-400">
          {type} · {formatDistance(distanceM)}
        </span>
        <GpxResultLabel result={controls.saves.results.get(id)} />
      </button>
      {fitLine && (
        <button
          type="button"
          className={iconButton}
          aria-label={t('gpx.fitLine', { label })}
          title={t('gpx.fitLine', { label })}
          onClick={() => {
            controls.change({ kind: 'focus', id })
            fitLine(id)
          }}
        >
          <Scan size={17} aria-hidden />
        </button>
      )}
    </li>
  )
}

export function GpxContents({ controls, selection, fitLine, onHoverFraction, onEditInPlanner, actions }: PreviewProps) {
  const { t } = useTranslation()
  const { lines, waypoints, notices } = selection.preview
  const points = t('gpx.waypoints', { count: waypoints.length })
  const focused = selection.focused === null ? null : lines[selection.focused]
  const sketch = useMemo(() => !fitLine && <GpxSketch selection={selection} />, [fitLine, selection])
  return (
    <div className="space-y-3 text-sm" data-gpx-preview="">
      <FileStatus controls={controls} />
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span role="status" className="font-medium">
          {t('gpx.found', { count: lines.length })}
        </span>
        <button type="button" className={`${gpxButton} text-xs`} onClick={controls.choose}>
          <FileUp size={15} aria-hidden />
          {t('gpx.replace')}
        </button>
      </div>
      <Notices notices={notices} />
      {sketch && <div className="h-40 rounded-lg bg-neutral-50 dark:bg-neutral-800">{sketch}</div>}
      {lines.length > 0 && (
        <ul className="max-h-52 overflow-y-auto">
          {lines.map(line => (
            <LineRow key={line.id} controls={controls} selection={selection} fitLine={fitLine} line={line} />
          ))}
        </ul>
      )}
      {lines.length > 0 && (
        <GpxImportActions controls={controls} selection={selection} onEditInPlanner={onEditInPlanner} />
      )}
      {actions}
      {waypoints.length > 0 && (
        <div className="flex items-start gap-1 px-1">
          <Visibility
            visible={selection.showWaypoints}
            label={t('gpx.visible', { label: points })}
            toggle={() => controls.change({ kind: 'waypoints' })}
          />
          <details className="min-w-0 flex-1 py-2">
            <summary className="cursor-pointer font-medium">{points}</summary>
            <ol className="max-h-32 list-decimal overflow-auto pl-7 text-xs [overflow-wrap:anywhere]">
              {waypoints.map(({ name }, i) => (
                <li key={i}>
                  <bdi>{name || t('gpx.wpt', { number: i + 1 })}</bdi>
                </li>
              ))}
            </ol>
          </details>
        </div>
      )}
      {focused && (
        <section>
          <h3 className="mb-1 font-medium [overflow-wrap:anywhere]">
            {t('gpx.profile')} · <bdi>{focused.name || t('gpx.course', { number: focused.id + 1 })}</bdi>
            {focused.parts > 1 && <> · {t('gpx.part', { part: focused.part, parts: focused.parts })}</>}
          </h3>
          <GpxProfile selection={selection} noElevation={t('gpx.noElevation')} onHoverFraction={onHoverFraction} />
        </section>
      )}
      <p className="text-xs text-neutral-500 dark:text-neutral-400">{t(fitLine ? 'gpx.mapPrivacy' : 'gpx.privacy')}</p>
    </div>
  )
}

export function RoutesGpxPreview({
  controls,
  onEditInPlanner,
}: {
  controls: GpxControls
  onEditInPlanner?: (draft: PlannedRoute, selection: GpxSelection) => void
}) {
  const { t } = useTranslation()
  const titleId = useId()
  return (
    <>
      <GpxInput controls={controls} />
      <button type="button" onClick={controls.choose} className={`${gpxButton} text-sm`}>
        <FileUp size={16} aria-hidden />
        {t('gpx.import')}
      </button>
      {controls.open && controls.selection && (
        <ModalShell
          onClose={controls.remove}
          ariaLabelledBy={titleId}
          maxWidth="max-w-xl"
          className="mx-2 flex max-h-[92dvh] w-full flex-col gap-3 p-4"
        >
          <ModalHeader titleId={titleId} onClose={controls.remove}>
            {t('gpx.title')}
          </ModalHeader>
          <div className="min-h-0 overflow-y-auto overscroll-contain">
            <GpxContents controls={controls} selection={controls.selection} onEditInPlanner={onEditInPlanner} />
          </div>
        </ModalShell>
      )}
    </>
  )
}
