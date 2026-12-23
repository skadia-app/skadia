import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { TargetName } from './CareLists'
import { targetKey, nameOf } from '../rows'
import { fieldClass, inputClass, secondaryClass } from '../controls'
import { DeleteCareEditor } from './DeleteCareEditor'
import { MeasurementEditor } from './MeasurementEditor'
import { TaskEditor } from './TaskEditor'
import type { CareChange, CareEditor, MaintenanceProps } from './types'
import { useCareEditorRecords } from './useCareEditorRecords'
import { WorkEditor } from './WorkEditor'
import { ReadState } from '../readState'
import { useCareRow } from '../useCareRow'
import { WorkshopDialog } from '../WorkshopDialog'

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
