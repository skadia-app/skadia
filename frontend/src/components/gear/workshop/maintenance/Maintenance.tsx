import { History, Plus, Repeat2, Ruler, Wrench } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { Pill } from '@/components/ui/Pill'
import { useAuthSessionRevision } from '@/lib/authSession'
import { useCurrentUserId } from '@/providers/UserProvider'
import { CareStatus, MeasurementList, TargetContext, TargetName, taskOrigin, WorkLog } from './CareLists'
import { targetKey, nameOf } from '../rows'
import { fieldClass, inputClass, linkClass, mutedClass, primaryClass, secondaryClass } from '../controls'
import { deletableEvent } from './commands'
import { DeleteCareEditor } from './DeleteCareEditor'
import { MeasurementEditor } from './MeasurementEditor'
import { filterCount, filterText, matchesFilter, noticeFilters, reminder } from './noticeState'
import { TaskEditor } from './TaskEditor'
import { TaskList } from './TaskList'
import { rowActionsClass } from './listLayout'
import type { CareChange, CareEditor, CareTab, CareView, MaintenanceProps } from './types'
import type { CareSection, Notice, NoticeFilter, ServiceSeries } from '@/api/workshop'
import { useCareEditorRecords } from './useCareEditorRecords'
import { WorkEditor } from './WorkEditor'
import { ReadState, SkeletonRows } from '../readState'
import { useCareSummary } from '../careSummary'
import { useCareRow } from '../useCareRow'
import { usePlaceLabel } from '../usePlaceLabel'
import { partDate } from '../dates'
import { WorkshopDialog } from '../WorkshopDialog'

const tabs: CareTab[] = ['tasks', 'measurements', 'log']
const tabIcons = { tasks: Wrench, measurements: Ruler, log: History, rotation: Repeat2 }
const listActions = {
  tasks: { heading: 'addTask', action: 'addWork' },
  measurements: { heading: 'addSeries', action: 'addReading' },
  log: { action: 'addWork' },
} as const

export function WorkshopMaintenance(props: MaintenanceProps) {
  const account = useCurrentUserId()
  const session = useAuthSessionRevision()
  return <MaintenancePanel key={`${account}:${session}`} {...props} />
}

function MaintenancePanel(props: MaintenanceProps) {
  const { t, i18n } = useTranslation()
  const { rows, zone, now, events, points, notices, onTargetSelect, onRotationNotice, hasMore, onLoadMore, focusId } =
    props
  const care = useCareSummary(zone)
  const place = usePlaceLabel(rows)
  const [localTab, setLocalTab] = useState<CareView>('tasks')
  const [localFilter, setLocalFilter] = useState<NoticeFilter>('all')
  const [editor, edit] = useState<CareEditor | null>(null)
  const [noticeFocus, setNoticeFocus] = useState<string>()
  const panel = useRef<HTMLDivElement>(null)
  const requestedTab = props.tab ?? localTab
  const tab = requestedTab === 'rotation' && !props.rotation ? 'tasks' : requestedTab
  const filter = props.filter ?? localFilter
  const focus = noticeFocus ?? focusId
  // The last loaded filter keeps its list and counts in place until the next one has arrived.
  const [settled, settle] = useState({ filter, notices })
  if (notices && notices !== settled.notices) settle({ filter, notices })
  const shown = notices || !props.loading ? { filter, notices } : settled
  const counts = (notices ?? settled.notices)?.counts
  // Filters without a match only push the others apart.
  const chips = noticeFilters.filter(name => name === 'all' || name === filter || !counts || filterCount(name, counts))

  function selectTab(value: CareView) {
    setLocalTab(value)
    setNoticeFocus(undefined)
    props.onTabChange?.(value)
  }

  useEffect(() => {
    if (editor || !focus || !panel.current) return
    const node = Array.from(panel.current.querySelectorAll<HTMLElement>('[data-care-id]')).find(
      el => el.dataset.careId === focus,
    )
    if (node) {
      node.focus({ preventScroll: true })
      node.scrollIntoView?.({ block: 'nearest' })
    }
  }, [editor, tab, focus, rows, events])

  const tasksInRows = new Set(rows.flatMap(row => (row.care?.definitions ?? []).map(task => task.id)))
  const extraNotices = (shown.notices?.rows ?? []).filter(notice => {
    if (notice.task && tasksInRows.has(notice.task.id)) return false
    // A followed notice stays visible even when the chosen filter would hide it.
    return notice.id === focus || matchesFilter(reminder(notice), shown.filter)
  })
  const noticeTasks =
    shown.filter !== 'all' && props.onFilterChange && shown.notices
      ? new Set((shown.notices.rows ?? []).flatMap(notice => (notice.task ? [notice.task.id] : [])))
      : undefined
  const byTarget = new Map(rows.map(row => [targetKey(row.target), row]))
  const section: CareSection | undefined =
    tab === 'tasks' ? 'notices' : tab === 'measurements' ? 'points' : tab === 'log' ? 'events' : undefined
  const heading = tab === 'tasks' || tab === 'measurements' ? listActions[tab].heading : undefined
  const action = tab === 'rotation' ? undefined : listActions[tab].action
  const today = partDate(now, zone, i18n.language)
  const listProps = { rows, zone, edit, onTargetSelect }

  const edited = editor?.kind === 'event' || editor?.kind === 'deleteEvent' ? editor.event : undefined
  const assemblyWork = edited && !deletableEvent(edited) ? edited : undefined

  function canFollow(notice: Notice, series?: ServiceSeries) {
    if (series) return true
    if (notice.kind === 'rotation') return !!(props.rotation || onRotationNotice)
    return !!onTargetSelect
  }

  function followNotice(notice: Notice, series?: ServiceSeries) {
    if (series) {
      selectTab('measurements')
      setNoticeFocus(series.id)
    } else if (notice.kind === 'rotation' && props.rotation) {
      selectTab('rotation')
      setNoticeFocus(notice.id)
    } else if (notice.kind === 'rotation') onRotationNotice?.(notice)
    else onTargetSelect?.(notice.target)
  }

  function selectFilter(value: NoticeFilter) {
    setLocalFilter(value)
    setNoticeFocus(undefined)
    props.onFilterChange?.(value)
  }

  function renderNotice(notice: Notice) {
    const row = byTarget.get(targetKey(notice.target))
    const series = row?.care?.series?.find(item => item.id === notice.measurement?.id)
    const origin = notice.kind === 'task' ? taskOrigin(notice, t) : undefined
    return (
      <>
        <div className="space-y-1">
          <TargetContext
            row={row ?? { target: notice.target, name: notice.targetName ?? '' }}
            onTargetSelect={onTargetSelect}
            context={[
              place(notice.position, row?.name ?? notice.targetName),
              notice.target.kind === 'part' ? notice.gearName : undefined,
            ]}
          />
          <button
            type="button"
            className={`${linkClass} text-start font-semibold`}
            disabled={!canFollow(notice, series)}
            onClick={() => followNotice(notice, series)}
          >
            {series?.name || notice.name || t(`workshop.care.notices.${notice.kind}`)}
          </button>
          {origin && <p className={mutedClass}>{origin}</p>}
        </div>
        <div className="space-y-1">
          <CareStatus state={notice.state} />
          <p className={mutedClass}>{care.summary(notice).interval}</p>
        </div>
        {notice.measurement && (
          <div className={rowActionsClass}>
            <button
              type="button"
              className={`h-9 ${secondaryClass}`}
              onClick={() => edit({ kind: 'point', target: notice.target, seriesId: notice.id })}
            >
              <Ruler className="size-4" aria-hidden="true" />
              {t('workshop.care.actions.addReading')}
            </button>
          </div>
        )}
      </>
    )
  }

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h3 className="text-lg font-semibold">{t('workshop.care.title')}</h3>
          <p className={mutedClass}>{t('workshop.care.today', { date: today })}</p>
        </div>
        {!!rows.length && action && (
          <div className="flex flex-wrap gap-2">
            {heading && (
              <button
                type="button"
                className={secondaryClass}
                onClick={() => edit({ kind: tab === 'tasks' ? 'task' : 'series' })}
              >
                <Plus className="size-4" aria-hidden="true" />
                {t(`workshop.care.actions.${heading}`)}
              </button>
            )}
            <button
              type="button"
              className={primaryClass}
              onClick={() => edit({ kind: tab === 'measurements' ? 'point' : 'event' })}
            >
              <Plus className="size-4" aria-hidden="true" />
              {t(`workshop.care.actions.${action}`)}
            </button>
          </div>
        )}
      </div>
      <div className="rounded-xl border border-neutral-200 dark:border-neutral-800">
        {/* The sub-tabs wrap on phones, so none of them lies out of view. */}
        <nav
          className="flex flex-wrap gap-x-1 border-b border-neutral-200 px-3 max-sm:px-1 dark:border-neutral-800"
          aria-label={t('workshop.care.title')}
        >
          {(props.rotation ? [...tabs, 'rotation' as const] : tabs).map(name => {
            const Icon = tabIcons[name]
            return (
              <button
                key={name}
                type="button"
                aria-current={tab === name ? 'page' : undefined}
                className={`inline-flex shrink-0 cursor-pointer items-center gap-1.5 rounded-t-lg border-b-2 px-3 py-3 text-sm max-sm:px-2 font-medium focus-visible:outline-2 focus-visible:outline-accent-DEFAULT ${tab === name ? 'border-accent-DEFAULT text-accent-DEFAULT' : 'border-transparent text-neutral-700 hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800'}`}
                onClick={() => selectTab(name)}
              >
                <Icon className="size-4 max-sm:hidden" aria-hidden="true" />
                {name === 'rotation' ? t('workshop.rotation.title') : t(`workshop.care.tabs.${name}`)}
              </button>
            )
          })}
        </nav>
        <div ref={panel} className="space-y-4 p-4">
          {tab === 'tasks' && (
            <div className="flex flex-wrap items-center gap-2">
              {chips.length > 1 && (
                <div
                  role="radiogroup"
                  aria-label={t('workshop.care.fields.filter')}
                  className="flex flex-wrap items-center gap-2"
                >
                  {chips.map(name => (
                    <Pill
                      key={name}
                      size="sm"
                      role="radio"
                      ariaChecked={filter === name}
                      active={filter === name}
                      onClick={() => selectFilter(name)}
                    >
                      {filterText(name, counts, t)}
                    </Pill>
                  ))}
                </div>
              )}
              {props.loading && props.listStatus}
            </div>
          )}
          {(tab === 'tasks' ? !props.loading : tab !== 'rotation') && props.listStatus}
          {props.loading && (tab === 'tasks' ? !shown.notices : tab !== 'rotation') && <SkeletonRows rows={4} />}
          {tab === 'tasks' && (!props.listStatus || (props.loading && shown.notices)) && (
            <div aria-busy={props.loading} className={props.loading ? 'opacity-60' : undefined}>
              <TaskList
                {...listProps}
                filter={shown.filter}
                matches={noticeTasks}
                notices={extraNotices}
                renderNotice={renderNotice}
                complete={!hasMore?.notices}
                onShowAll={() => selectFilter('all')}
                focusId={focus}
              />
            </div>
          )}
          {tab === 'measurements' && !props.listStatus && <MeasurementList {...listProps} points={points ?? []} />}
          {tab === 'log' && !props.listStatus && (
            <WorkLog {...listProps} events={events ?? []} correctsWork={!!props.renderWorkCorrection} />
          )}
          {tab === 'rotation' && props.rotation?.({ focusId: focus, edit })}
          {section && hasMore?.[section] && onLoadMore && (
            <button type="button" className={secondaryClass} onClick={() => onLoadMore(section)}>
              {t('workshop.care.actions.more')}
            </button>
          )}
        </div>
      </div>
      {editor &&
        createPortal(
          assemblyWork ? (
            props.renderWorkCorrection?.({
              event: assemblyWork,
              mode: editor.kind === 'event' ? 'correct' : 'cancel',
              onClose: () => edit(null),
            })
          ) : (
            <EditorDialog editor={editor} props={props} onClose={() => edit(null)} />
          ),
          document.body,
        )}
    </section>
  )
}

/** A new task or entry carries the name of the action that opened it. */
function editorTitle(editor: CareEditor) {
  if (editor.kind === 'task' && editor.clarify) return 'workshop.care.actions.clarify'
  if (editor.kind === 'task' && !editor.task) return 'workshop.care.actions.addTask'
  if (editor.kind === 'event' && !editor.event) return 'workshop.care.actions.addWork'
  return `workshop.care.editor.${editor.kind}`
}

export function EditorDialog({
  editor: opened,
  props,
  onClose,
}: {
  editor: CareEditor
  props: MaintenanceProps
  onClose: () => void
}) {
  const { t } = useTranslation()
  const [editor, setEditor] = useState(opened)
  const [selected, setSelected] = useState(() =>
    editor.target ? targetKey(editor.target) : props.rows.length === 1 ? targetKey(props.rows[0].target) : '',
  )
  const chosen = props.rows.find(item => targetKey(item.target) === selected)
  const item = useCareRow(editor.target, props.rows)
  const row = editor.target ? item.row : chosen
  const { records, ready, state } = useCareEditorRecords(editor, row)
  function review(changes: CareChange[]) {
    props.onReview(changes, onClose)
  }

  function contents() {
    if (!row) return null
    if (!ready) return state
    const details = { ...props, ...records }
    if (editor.kind === 'task') {
      return (
        <TaskEditor
          {...details}
          row={row}
          task={editor.task}
          clarify={editor.clarify}
          sharesPending={state}
          onClose={onClose}
          onReview={review}
          onDelete={task => setEditor({ kind: 'deleteTask', target: task.target, task })}
        />
      )
    }
    if (editor.kind === 'event') {
      return (
        <WorkEditor
          {...details}
          row={row}
          event={editor.event}
          taskId={editor.taskId}
          presetTime={editor.presetTime}
          sharesPending={state}
          onClose={onClose}
          onReview={review}
        />
      )
    }
    if (editor.kind === 'series' || editor.kind === 'point') {
      return (
        <MeasurementEditor
          {...details}
          row={row}
          kind={editor.kind}
          series={editor.kind === 'series' ? editor.series : undefined}
          point={editor.kind === 'point' ? editor.point : undefined}
          seriesId={editor.kind === 'point' ? editor.seriesId : undefined}
          preset={editor.kind === 'point' ? editor.preset : undefined}
          onClose={onClose}
          onReview={review}
        />
      )
    }
    return <DeleteCareEditor {...details} editor={editor} onClose={onClose} onReview={review} />
  }

  return (
    <WorkshopDialog title={t(editorTitle(editor))} onClose={onClose}>
      <div className="space-y-3">
        {editor.target && row ? (
          <TargetName row={row} />
        ) : editor.target && (item.pending || item.failed) ? (
          <ReadState pending={item.pending} failed={item.failed} onRetry={item.retry} />
        ) : editor.target ? (
          <p role="alert" className="text-sm">
            {t('workshop.care.targetMissing')}
          </p>
        ) : (
          <label className={fieldClass}>
            {t('workshop.care.fields.target')}
            <select className={inputClass} value={selected} onChange={event => setSelected(event.target.value)}>
              <option value="">{t('workshop.care.fields.chooseTarget')}</option>
              {props.rows.map(item => (
                <option key={targetKey(item.target)} value={targetKey(item.target)}>
                  {nameOf(item)}
                </option>
              ))}
            </select>
          </label>
        )}
        <div key={selected}>{contents()}</div>
        {(!row || !ready) && (
          <div className="flex justify-end">
            <button type="button" className={secondaryClass} onClick={onClose}>
              {t('gearPages.actions.cancel')}
            </button>
          </div>
        )}
      </div>
    </WorkshopDialog>
  )
}
