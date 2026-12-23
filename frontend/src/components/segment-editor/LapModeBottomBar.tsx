// frontend/src/components/segment-editor/LapModeBottomBar.tsx
import { Flag } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import { BarButton, SegmentEditorBar, type SegmentEditorBarActions } from './SegmentEditorBar'

export interface LapModeBottomBarProps extends SegmentEditorBarActions {
  detectedLaps: number
  onBack: () => void
}

export function LapModeBottomBar({ detectedLaps, onBack, ...actions }: LapModeBottomBarProps) {
  const { t } = useTranslation()
  const hasLaps = detectedLaps >= 1

  return (
    <SegmentEditorBar {...actions} canSave={hasLaps}>
      {/* Lap count indicator */}
      <div className="flex flex-1 items-center gap-1.5">
        <Flag
          className={cn(
            'size-3.5 shrink-0',
            hasLaps ? 'text-accent-DEFAULT' : 'text-neutral-400 dark:text-neutral-600',
          )}
        />
        {hasLaps ? (
          <span className="text-xs font-medium text-neutral-700 dark:text-neutral-300">
            {t('segmentEditor.lap.detected', { count: detectedLaps })}
          </span>
        ) : (
          <span className="text-xs text-neutral-400 dark:text-neutral-500">
            {t('segmentEditor.lap.clickTrackHint')}
          </span>
        )}
      </div>
      <BarButton label={t('common.back')} onClick={onBack} />
    </SegmentEditorBar>
  )
}
