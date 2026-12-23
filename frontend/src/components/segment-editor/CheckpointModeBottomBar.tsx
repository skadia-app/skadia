import { Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { BarButton, SegmentEditorBar, type SegmentEditorBarActions } from './SegmentEditorBar'

interface CheckpointModeBottomBarProps extends SegmentEditorBarActions {
  controlCount: number
  onClear: () => void
}

export function CheckpointModeBottomBar({ controlCount, onClear, ...actions }: CheckpointModeBottomBarProps) {
  const { t } = useTranslation()
  return (
    <SegmentEditorBar {...actions} canSave={controlCount >= 2}>
      <div className="flex-1 text-xs text-neutral-600 dark:text-neutral-300">
        {t('segmentDetail.controls.checkpoints', { count: controlCount })}
      </div>
      <BarButton
        icon={<Trash2 />}
        label={t('segmentEditor.checkpoint.clear')}
        onClick={onClear}
        disabled={controlCount === 0}
      />
    </SegmentEditorBar>
  )
}
