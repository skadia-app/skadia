import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router-dom'
import { ModalShell } from '@/components/ui/ModalShell'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import ColorPicker from '@/components/ColorPicker'
import { activitiesWithTagPath, getTagBadgeStyle } from '@/lib/tagUtils'
import { fmtDateCompact, fmtNumber } from '@/lib/format'
import { displayActivityTitle } from '@/lib/activityTitle'
import { useAuthImage } from '@/hooks/useAuthImage'
import AuthenticatedImage from '@/components/AuthenticatedImage'
import AuthenticatedMedia from '@/components/AuthenticatedMedia'
import { isVideoPhoto, type ActivityPhoto } from '@/api/activityPhotos'
import { updateTag, fetchTagActivities, clearTagCoverImage, type Tag, type TagActivity } from '@/api/tags'
import { updateListedTag } from '@/hooks/useTagList'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'
import { useTaggedPhotos } from './useTaggedPhotos'

interface LocationTagPopupProps {
  selectedLocationTag: Tag
  onClose: () => void
}

const NO_ACTIVITIES: TagActivity[] = []

export function LocationTagPopup({ selectedLocationTag, onClose }: LocationTagPopupProps) {
  const { t, i18n } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()

  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const selectedLocationTagId = selectedLocationTag.id
  const {
    data: tagActivities = NO_ACTIVITIES,
    isLoading: tagActivitiesLoading,
    isLoadingError: tagActivitiesFailed,
  } = useQuery({
    queryKey: ['tag-activities', selectedLocationTagId],
    queryFn: () => fetchTagActivities(selectedLocationTagId),
  })
  function updateCover(tag: Tag) {
    updateListedTag(queryClient, tag.id, { cover_file_id: tag.cover_file_id })
  }
  const activityCount = selectedLocationTag.activity_count
  const coverImageBlobUrl = useAuthImage(
    selectedLocationTag.cover_file_id ? `/tags/${selectedLocationTag.id}/cover` : undefined,
  )

  // Location tag popup: photos and gallery state
  const tagPhotos = useTaggedPhotos(tagActivities)
  const [tagGalleryOpen, setTagGalleryOpen] = useState(false)
  const [tagGallerySelectMode, setTagGallerySelectMode] = useState(false)
  const [tagLightboxPhoto, setTagLightboxPhoto] = useState<ActivityPhoto | null>(null)

  return (
    <>
      <ModalShell
        onClose={onClose}
        ariaLabel={selectedLocationTag.name}
        maxWidth="max-w-sm"
        className="w-full mx-4 p-0 overflow-hidden"
      >
        <div className="flex flex-col max-h-[85vh]">
          {/* GPS Coordinates */}
          <div className="px-4 pt-3 pb-0 flex items-center justify-between flex-shrink-0">
            <span className="text-xs text-neutral-400 font-mono">
              {selectedLocationTag.lat?.toFixed(5)}, {selectedLocationTag.lng?.toFixed(5)}
            </span>
            <button
              aria-label={t('common.close')}
              onClick={onClose}
              className="text-neutral-400 hover:text-neutral-600 dark:hover:text-neutral-300 cursor-pointer"
            >
              <svg className="w-4 h-4" viewBox="0 0 20 20" fill="currentColor">
                <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
              </svg>
            </button>
          </div>

          {/* Cover Image */}
          {selectedLocationTag.cover_file_id ? (
            <div className="relative flex-shrink-0 mt-2">
              {coverImageBlobUrl ? (
                <img src={coverImageBlobUrl} alt="" className="w-full h-36 object-cover" />
              ) : (
                <div className="w-full h-36 bg-neutral-100 dark:bg-neutral-800 animate-pulse" />
              )}
              <button
                onClick={async () => {
                  const clearedTag = await clearTagCoverImage(selectedLocationTag.id)
                  updateCover(clearedTag)
                }}
                className="absolute top-1.5 right-1.5 bg-black/50 hover:bg-black/70 text-white rounded-full w-5 h-5 flex items-center justify-center text-xs cursor-pointer"
                title={t('map.locationTags.removeCoverImage')}
              >
                <svg className="w-3 h-3" viewBox="0 0 20 20" fill="currentColor">
                  <path d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z" />
                </svg>
              </button>
            </div>
          ) : null}

          {/* Cover image buttons */}
          <div className="px-4 pt-2 pb-0 flex gap-2 flex-shrink-0">
            <label className="flex items-center gap-1 text-xs text-neutral-500 dark:text-neutral-400 hover:text-accent-DEFAULT cursor-pointer">
              <input
                type="file"
                accept="image/*"
                className="hidden"
                onChange={async e => {
                  const file = e.target.files?.[0]
                  if (!file) return
                  const { uploadTagCoverImage } = await import('@/api/tags')
                  try {
                    const updatedTag = await uploadTagCoverImage(selectedLocationTag.id, file)
                    // Update cache immediately → live without refetch delay
                    updateCover(updatedTag)
                  } catch (err) {
                    console.error('Cover image upload failed:', err)
                  }
                }}
              />
              <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fillRule="evenodd"
                  d="M1 8a2 2 0 012-2h.93a2 2 0 001.664-.89l.812-1.22A2 2 0 018.07 3h3.86a2 2 0 011.664.89l.812 1.22A2 2 0 0016.07 6H17a2 2 0 012 2v7a2 2 0 01-2 2H3a2 2 0 01-2-2V8zm13.5 3a4.5 4.5 0 11-9 0 4.5 4.5 0 019 0zM10 14a2.5 2.5 0 100-5 2.5 2.5 0 000 5z"
                  clipRule="evenodd"
                />
              </svg>
              {selectedLocationTag.cover_file_id
                ? t('map.locationTags.replaceCoverImage')
                : t('map.locationTags.addCoverImage')}
            </label>
            {tagPhotos.length > 0 && (
              <button
                onClick={() => {
                  setTagGalleryOpen(true)
                  setTagGallerySelectMode(true)
                }}
                className="flex items-center gap-1 text-xs text-neutral-500 dark:text-neutral-400 hover:text-accent-DEFAULT cursor-pointer"
              >
                <svg className="w-3.5 h-3.5" viewBox="0 0 20 20" fill="currentColor">
                  <path
                    fillRule="evenodd"
                    d="M4 3a2 2 0 00-2 2v10a2 2 0 002 2h12a2 2 0 002-2V5a2 2 0 00-2-2H4zm12 12H4l4-8 3 6 2-4 3 6z"
                    clipRule="evenodd"
                  />
                </svg>
                {t('map.locationTags.fromActivities')}
              </button>
            )}
          </div>

          {/* Tag name + color */}
          <div className="px-4 pt-3 pb-2 flex items-center gap-3 flex-shrink-0 border-b border-neutral-100 dark:border-neutral-800">
            <span
              className="inline-block min-w-0 [overflow-wrap:anywhere] px-3 py-1 rounded-full text-sm font-semibold cursor-pointer hover:opacity-80 transition-opacity"
              style={getTagBadgeStyle(selectedLocationTag.color)}
              onClick={() => {
                navigate(`/workshop/tags?edit=${selectedLocationTag.id}`)
                onClose()
              }}
            >
              {selectedLocationTag.name}
            </span>
            <ColorPicker
              value={safeCssColor(selectedLocationTag.color, DEFAULT_TAG_COLOR)}
              onChange={async hex => {
                await updateTag(selectedLocationTag.id, { color: hex })
                queryClient.invalidateQueries({ queryKey: ['tags'] })
              }}
            />
          </div>

          {/* Activity list */}
          <div className="flex-shrink-0">
            <div className="px-4 pt-2 pb-1">
              <span className="text-xs font-medium text-neutral-500 dark:text-neutral-400">
                {tagActivities.length > 0 && tagActivities.length < activityCount
                  ? t('tagsPage.activities.limited', {
                      shown: fmtNumber(tagActivities.length, {}, i18n.language),
                      total: fmtNumber(activityCount, {}, i18n.language),
                    })
                  : t('map.locationTags.activityCount', { count: activityCount })}
              </span>
            </div>
            {tagActivitiesLoading ? (
              <div className="flex items-center justify-center py-4 text-sm text-neutral-400">
                {t('common.loading')}
              </div>
            ) : tagActivitiesFailed ? (
              <div className="px-4 py-3 text-sm text-red-600 dark:text-red-400 text-center">
                {t('tagsPage.activities.loadError')}
              </div>
            ) : tagActivities.length === 0 ? (
              <div className="px-4 py-3 text-sm text-neutral-400 text-center">
                {selectedLocationTag.description && <p className="mb-1 text-xs">{selectedLocationTag.description}</p>}
                <Link
                  to={activitiesWithTagPath(selectedLocationTagId)}
                  onClick={onClose}
                  className="inline-block py-1 text-accent-DEFAULT hover:underline"
                >
                  {t('tagsPage.activities.noneCounted')}
                </Link>
              </div>
            ) : (
              <ul className="divide-y divide-neutral-100 dark:divide-neutral-800 max-h-[200px] overflow-y-auto">
                {tagActivities.map(act => {
                  const displayTitle = displayActivityTitle(act, t('activities.row.noTitle'))
                  const date = fmtDateCompact(act.started_at, act.timezone)
                  const dist = act.distance_m != null ? formatDistanceCompact(act.distance_m) : null
                  return (
                    <li key={act.id}>
                      <a
                        href={`/activities/${act.id}`}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="flex items-center justify-between px-4 py-2 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 transition-colors"
                        onClick={() => onClose()}
                      >
                        <div>
                          <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200 truncate max-w-[180px]">
                            {displayTitle}
                          </p>
                          <p className="text-xs text-neutral-400">{date}</p>
                        </div>
                        {dist && <span className="text-xs text-neutral-400 ml-2 flex-shrink-0">{dist}</span>}
                      </a>
                    </li>
                  )
                })}
              </ul>
            )}
          </div>

          {/* Gallery section */}
          {tagPhotos.length > 0 && (
            <div className="border-t border-neutral-100 dark:border-neutral-800 flex-shrink-0">
              <button
                onClick={() => setTagGalleryOpen(!tagGalleryOpen)}
                className="w-full flex items-center justify-between px-4 py-2 text-xs text-neutral-500 dark:text-neutral-400 hover:bg-neutral-50 dark:hover:bg-neutral-800/50 cursor-pointer"
              >
                <span>{t('map.locationTags.galleryCount', { count: tagPhotos.length })}</span>
                <svg
                  className={`w-3.5 h-3.5 transition-transform ${tagGalleryOpen ? 'rotate-180' : ''}`}
                  viewBox="0 0 20 20"
                  fill="currentColor"
                >
                  <path
                    fillRule="evenodd"
                    d="M5.23 7.21a.75.75 0 011.06.02L10 11.168l3.71-3.938a.75.75 0 111.08 1.04l-4.25 4.5a.75.75 0 01-1.08 0l-4.25-4.5a.75.75 0 01.02-1.06z"
                    clipRule="evenodd"
                  />
                </svg>
              </button>
              {tagGalleryOpen && (
                <div className="px-3 pb-3 max-h-48 overflow-y-auto">
                  {tagGallerySelectMode && (
                    <p className="text-xs text-accent-DEFAULT mb-2 text-center">
                      {t('map.locationTags.chooseCoverPhoto')}
                    </p>
                  )}
                  <div className="grid grid-cols-3 gap-1.5">
                    {tagPhotos.map(photo => (
                      <div
                        key={photo.id}
                        className={`relative aspect-square rounded overflow-hidden cursor-pointer ${tagGallerySelectMode ? 'hover:ring-2 hover:ring-accent-DEFAULT' : ''}`}
                        onClick={async () => {
                          if (tagGallerySelectMode) {
                            const { setTagCoverImageFromPhoto } = await import('@/api/tags')
                            const updatedTag = await setTagCoverImageFromPhoto(
                              selectedLocationTag.id,
                              photo.full_url,
                              photo.id,
                            )
                            updateCover(updatedTag)
                            setTagGallerySelectMode(false)
                          } else {
                            setTagLightboxPhoto(photo)
                          }
                        }}
                      >
                        <AuthenticatedImage src={photo.thumb_url} alt="" className="w-full h-full object-cover" />
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </div>
      </ModalShell>
      {tagLightboxPhoto && <TagLightbox photo={tagLightboxPhoto} onClose={() => setTagLightboxPhoto(null)} />}
    </>
  )
}

function TagLightbox({ photo, onClose }: { photo: ActivityPhoto; onClose: () => void }) {
  const { t } = useTranslation()
  const { panelRef, handleFocus, handleKeyDown } = useDialogFocus(onClose)
  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={photo.original_filename || t('common.dialog')}
      ref={panelRef}
      tabIndex={-1}
      onFocus={handleFocus}
      onKeyDown={handleKeyDown}
      className="fixed inset-0 z-[60] flex items-center justify-center bg-black/80"
      onClick={event => {
        if (event.target === event.currentTarget || !isVideoPhoto(photo)) onClose()
      }}
    >
      <button
        type="button"
        aria-label={t('common.close')}
        onClick={onClose}
        className="absolute top-4 right-4 z-10 flex h-9 w-9 items-center justify-center rounded-full bg-black/60 text-white hover:bg-black/80 cursor-pointer"
      >
        <X className="h-5 w-5" />
      </button>
      {isVideoPhoto(photo) ? (
        <AuthenticatedMedia photo={photo} className="max-w-full max-h-full rounded shadow-2xl" />
      ) : (
        <AuthenticatedImage
          src={photo.full_url}
          alt={photo.original_filename}
          className="max-w-full max-h-full object-contain rounded shadow-2xl"
        />
      )}
    </div>
  )
}
