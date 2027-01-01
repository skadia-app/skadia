import { useTranslation } from 'react-i18next'
import { useUser } from '@/providers/UserProvider'
import { useEnrichmentSettings } from '@/lib/useEnrichmentSettings'
import { recomputePhotoPreviews, recomputePhotoThumbnails, recomputePhotoEmbeddings } from '@/api/activityPhotos'
import { useToast } from '@/lib/toast'
import { SettingsSection } from '@/components/ui/SettingsSection'
import { CommitSlider } from '@/components/ui/CommitSlider'
import { LoadFailed } from '@/components/gear/workshop/readState'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useCapabilities } from '@/hooks/useCapabilities'

const PREVIEW_SIZE_OPTIONS = [
  { value: '1080p', labelKey: 'settingsPage.photo.previewSizes.1080p' },
  { value: 'wqhd', labelKey: 'settingsPage.photo.previewSizes.wqhd' },
  { value: '4k', labelKey: 'settingsPage.photo.previewSizes.4k' },
  { value: 'original', labelKey: 'settingsPage.photo.previewSizes.original' },
] as const

export function PhotoPreviewSection() {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const { isAdmin } = useUser()
  const { data: capabilities } = useCapabilities()

  const { settings, isLoading, isError, refetch, mutation } = useEnrichmentSettings()

  const photoEmbeddingsAvailable = featureAvailable(capabilities, 'photo_embeddings')

  async function handleRecompute() {
    const [previewResult, thumbResult] = await Promise.allSettled([
      recomputePhotoPreviews(),
      recomputePhotoThumbnails(),
    ])
    const anyFailed = previewResult.status === 'rejected' || thumbResult.status === 'rejected'
    const anyStarted = previewResult.status === 'fulfilled' || thumbResult.status === 'fulfilled'
    if (anyStarted) {
      addToast({
        type: 'info',
        title: t('settingsPage.photo.previewGenerationStarted'),
        message: t('settingsPage.import.progressInHeader'),
      })
    }
    if (anyFailed) {
      addToast({ type: 'error', title: t('settingsPage.photo.previewGenerationPartialFailure'), duration: 0 })
    }
  }

  async function handleRecomputeEmbeddings() {
    try {
      const result = await recomputePhotoEmbeddings()
      addToast({
        type: 'info',
        title: t('settingsPage.photo.embeddingIndexStarted'),
        message: t('settingsPage.import.phashBackfillQueued', { count: result.queued }),
      })
    } catch {
      addToast({ type: 'error', title: t('settingsPage.photo.embeddingIndexFailed'), duration: 0 })
    }
  }

  const currentSize =
    PREVIEW_SIZE_OPTIONS.find(option => option.value === settings?.photo_preview_size)?.value ?? 'wqhd'
  const savedFrames = settings?.video_clip_frames ?? 4

  return (
    <SettingsSection title={t('settingsPage.photo.title')} description={t('settingsPage.photo.description')}>
      {isError && !settings && <LoadFailed text={t('settingsPage.analysis.loadFailed')} onRetry={refetch} />}

      <div
        role="group"
        aria-label={t('settingsPage.photo.title')}
        className="grid grid-cols-2 sm:grid-cols-4 sm:w-fit gap-px rounded-lg bg-neutral-200 dark:bg-neutral-700 border border-neutral-200 dark:border-neutral-700 overflow-hidden"
      >
        {PREVIEW_SIZE_OPTIONS.map(({ value, labelKey }) => (
          <button
            key={value}
            aria-pressed={currentSize === value}
            onClick={() =>
              mutation.mutate(
                { photo_preview_size: value },
                { onSuccess: () => addToast({ type: 'success', title: t('settingsPage.photo.settingSaved') }) },
              )
            }
            disabled={!settings || mutation.isPending}
            className={`px-4 py-1.5 text-sm font-medium whitespace-nowrap cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${
              currentSize === value
                ? 'bg-accent-DEFAULT text-white'
                : 'bg-white dark:bg-neutral-900 text-neutral-600 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800'
            }`}
          >
            {t(labelKey)}
          </button>
        ))}
      </div>

      {photoEmbeddingsAvailable && (
        <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800/60 space-y-3">
          <div>
            <h3 className="text-sm font-medium text-neutral-900 dark:text-neutral-100 mb-1">
              {t('settingsPage.photo.videoFramesTitle')}
            </h3>
            <p className="text-xs text-neutral-500 dark:text-neutral-400 mb-3">
              {t('settingsPage.photo.videoFramesDescription')}
            </p>

            <CommitSlider
              min={1}
              max={10}
              step={1}
              value={savedFrames}
              onCommit={video_clip_frames => mutation.mutateAsync({ video_clip_frames })}
              disabled={!settings}
              aria-label={t('settingsPage.photo.videoFramesTitle')}
              className="flex-1 accent-accent-DEFAULT cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
            >
              {(input, currentFrames) => (
                <>
                  {/* Timeline-Visualisierung */}
                  <div className="relative h-6 flex items-center mb-1">
                    <div className="absolute inset-x-0 top-1/2 -translate-y-1/2 h-px bg-neutral-300 dark:bg-neutral-600" />
                    {Array.from({ length: currentFrames }, (_, i) => {
                      const pct =
                        currentFrames >= 4 ? (i / (currentFrames - 1)) * 100 : ((i + 1) / (currentFrames + 1)) * 100
                      return (
                        <div
                          key={i}
                          className="absolute top-1/2 -translate-y-1/2 -translate-x-1/2 w-3 h-3 rounded-full bg-accent-DEFAULT shadow-sm"
                          style={{ left: `${pct}%` }}
                        />
                      )
                    })}
                  </div>
                  <div className="flex justify-between text-xs text-neutral-400 dark:text-neutral-500 mb-3">
                    <span>{t('settingsPage.photo.timelineStart')}</span>
                    <span>{t('settingsPage.photo.timelineEnd')}</span>
                  </div>

                  <div className="flex items-center gap-4">
                    {input}
                    <span className="text-sm font-medium text-neutral-900 dark:text-neutral-100 w-8 text-center tabular-nums">
                      {currentFrames}
                    </span>
                  </div>
                </>
              )}
            </CommitSlider>
          </div>
        </div>
      )}

      {isAdmin && (
        <div className="pt-2 border-t border-neutral-100 dark:border-neutral-800/60 space-y-3">
          {[
            {
              label: t('settingsPage.photo.recomputePreviews'),
              onClick: handleRecompute,
              desc: t('settingsPage.photo.recomputePreviewsDescription'),
            },
            ...(photoEmbeddingsAvailable
              ? [
                  {
                    label: t('settingsPage.photo.recomputeEmbeddings'),
                    onClick: handleRecomputeEmbeddings,
                    desc: t('settingsPage.photo.recomputeEmbeddingsDescription'),
                  },
                ]
              : []),
          ].map(({ label, onClick, desc }) => (
            <div key={label} className="flex items-center gap-3">
              <button
                onClick={onClick}
                disabled={isLoading}
                className="cursor-pointer whitespace-nowrap px-4 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors min-w-[200px]"
              >
                {label}
              </button>
              <p className="text-xs text-neutral-400 dark:text-neutral-500">{desc}</p>
            </div>
          ))}
        </div>
      )}
    </SettingsSection>
  )
}
