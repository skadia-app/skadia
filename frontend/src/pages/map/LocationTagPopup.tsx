import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { X } from 'lucide-react'
import { ModalShell } from '@/components/ui/ModalShell'
import { useDialogFocus } from '@/hooks/useDialogFocus'
import AuthenticatedImage from '@/components/AuthenticatedImage'
import AuthenticatedMedia from '@/components/AuthenticatedMedia'
import { isVideoPhoto, type ActivityPhoto } from '@/api/activityPhotos'
import type { Tag } from '@/api/tags'
import { useAssignToLocationTag } from '@/hooks/useAssignToLocationTag'
import { AddUnlocatedActivities } from './AddUnlocatedActivities'
import { LocationTagDetails } from './LocationTagDetails'
import { useLocationTagDetails } from './useLocationTagDetails'

interface LocationTagPopupProps {
  selectedLocationTag: Tag
  onClose: () => void
}

export function LocationTagPopup({ selectedLocationTag, onClose }: LocationTagPopupProps) {
  const details = useLocationTagDetails(selectedLocationTag)
  const { tagLightboxPhoto, setTagLightboxPhoto } = details

  const assignment = useAssignToLocationTag()
  const [addingActivities, setAddingActivities] = useState(false)
  const addButton = useRef<HTMLButtonElement>(null)
  const leftDetails = useRef(false)
  useEffect(() => {
    if (addingActivities) leftDetails.current = true
    else if (leftDetails.current) addButton.current?.focus()
  }, [addingActivities])

  function close() {
    if (!assignment.isPending) onClose()
  }

  return (
    <>
      <ModalShell
        onClose={close}
        ariaLabel={selectedLocationTag.name}
        maxWidth="max-w-sm"
        className="w-full mx-4 p-0 overflow-hidden"
      >
        {addingActivities ? (
          <AddUnlocatedActivities
            tag={selectedLocationTag}
            assignment={assignment}
            onBack={() => setAddingActivities(false)}
            onClose={close}
          />
        ) : (
          <LocationTagDetails
            selectedLocationTag={selectedLocationTag}
            details={details}
            onClose={close}
            onAddActivities={() => {
              assignment.reset()
              setAddingActivities(true)
            }}
            addButtonRef={addButton}
          />
        )}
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
          src={photo.preview_url || photo.full_url}
          alt={photo.original_filename}
          className="max-w-full max-h-full object-contain rounded shadow-2xl"
        />
      )}
    </div>
  )
}
