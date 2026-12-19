import { useTranslation } from 'react-i18next'
import { CheckpointControlsList } from './CheckpointControlsList'
import { normalizeCheckpointControlOrder } from './checkpointGeometry'
import type { CheckpointInsertShape, useSegmentCourseState } from './courseEditing'

type CheckpointEditing = Pick<
  ReturnType<typeof useSegmentCourseState>,
  | 'checkpointControls'
  | 'setCheckpointControls'
  | 'checkpointInsertShape'
  | 'setCheckpointInsertShape'
  | 'checkpointInsertRadiusM'
  | 'setCheckpointInsertRadiusM'
>

export function CheckpointEditorPanel({ editor }: { editor: CheckpointEditing }) {
  const { t } = useTranslation()
  const {
    checkpointControls,
    setCheckpointControls,
    checkpointInsertShape,
    setCheckpointInsertShape,
    checkpointInsertRadiusM,
    setCheckpointInsertRadiusM,
  } = editor
  return (
    <>
      <div className="border-t border-neutral-200 bg-white p-3 text-xs dark:border-neutral-800 dark:bg-neutral-900">
        <div className="mb-2 font-semibold uppercase text-neutral-500 dark:text-neutral-400">
          {t('segmentEditor.checkpoint.newCheckpoint')}
        </div>
        <div className="grid grid-cols-2 gap-2">
          <label className="text-neutral-600 dark:text-neutral-300">
            {t('segmentEditor.checkpoint.shape')}
            <select
              value={checkpointInsertShape}
              onChange={e => setCheckpointInsertShape(e.target.value as CheckpointInsertShape)}
              className="mt-1 w-full rounded border border-neutral-200 bg-white px-2 py-1 dark:border-neutral-700 dark:bg-neutral-900"
            >
              <option value="point">{t('segmentEditor.checkpoint.shapes.point')}</option>
              <option value="circle">{t('segmentEditor.checkpoint.shapes.circle')}</option>
              <option value="polygon">{t('segmentEditor.checkpoint.shapes.polygon')}</option>
            </select>
          </label>
          <label className="text-neutral-600 dark:text-neutral-300">
            {t('segmentEditor.checkpoint.radius')}
            <input
              type="number"
              min={1}
              max={5000}
              value={checkpointInsertRadiusM}
              onChange={e => setCheckpointInsertRadiusM(Math.min(5000, Math.max(1, Number(e.target.value) || 1)))}
              className="mt-1 w-full rounded border border-neutral-200 bg-white px-2 py-1 dark:border-neutral-700 dark:bg-neutral-900"
            />
          </label>
        </div>
      </div>
      <CheckpointControlsList
        controls={checkpointControls}
        onRemove={index =>
          setCheckpointControls(prev => normalizeCheckpointControlOrder(prev.filter((_, i) => i !== index)))
        }
        onMove={(index, direction) =>
          setCheckpointControls(prev => {
            const next = [...prev]
            const target = index + direction
            if (target < 0 || target >= next.length) return prev
            ;[next[index], next[target]] = [next[target], next[index]]
            return normalizeCheckpointControlOrder(next)
          })
        }
        onUpdate={(index, patch) =>
          setCheckpointControls(prev =>
            normalizeCheckpointControlOrder(
              prev.map((control, idx) => (idx === index ? { ...control, ...patch } : control)),
            ),
          )
        }
      />
    </>
  )
}
