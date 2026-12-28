import { useId, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useQueryClient } from '@tanstack/react-query'
import { ApiError } from '@/api/client'
import { createLocationTag, type Tag } from '@/api/tags'
import { DEFAULT_LOCATION_TAG_COLOR, LocationTagFields } from '@/components/LocationTagFields'
import { TagListStatus } from '@/components/TagListStatus'
import { ModalShell } from '@/components/ui/ModalShell'
import { refreshTagList } from '@/hooks/useTagList'
import { authSession } from '@/lib/authSession'
import { DEFAULT_TAG_COLOR, safeCssColor } from '@/lib/cssColor'
import { findNearbyLocationTags } from '@/lib/geoUtils'
import { formatMapCoordinates } from '@/lib/mapCoordinates'
import { useToast } from '@/lib/toast'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import type { useLocationTags } from './useLocationTags'

type Dialogs = ReturnType<typeof useLocationTags>['dialogs']
type Props = NonNullable<Dialogs['newTag']> & Pick<Dialogs, 'tagListStatus'>

function creationError(error: unknown) {
  if (!(error instanceof ApiError)) return 'uncertain'
  return error.status === 409 ? 'conflict' : 'failed'
}

export function NewLocationTagDialog({
  point,
  locationTags,
  showLocationTags,
  close,
  openExisting,
  tagListStatus,
}: Props) {
  const { t } = useTranslation()
  const { addToast } = useToast()
  const client = useQueryClient()
  const titleId = useId()
  const [name, setName] = useState('')
  const [color, setColor] = useState(DEFAULT_LOCATION_TAG_COLOR)
  const [error, setError] = useState<'conflict' | 'failed' | 'uncertain' | null>(null)
  const [saving, setSaving] = useState(false)
  const sending = useRef(false)
  const dirty = Boolean(name) || color.toLowerCase() !== DEFAULT_LOCATION_TAG_COLOR

  async function save() {
    // Guard even a second submit in the same event, before disabled reaches the DOM.
    if (sending.current || !name.trim()) return
    const session = authSession
    sending.current = true
    setSaving(true)
    setError(null)
    let created: Tag
    try {
      created = await createLocationTag({ name, color, ...point })
    } catch (reason) {
      if (session !== authSession) return
      sending.current = false
      setSaving(false)
      const error = creationError(reason)
      setError(error)
      if (error === 'uncertain') refreshTagList(client)
      return
    }
    if (session !== authSession) return
    refreshTagList(client, created)
    close()
    if (!showLocationTags) addToast({ type: 'success', title: t('map.locationMenu.tagCreated') })
  }

  function cancel() {
    if (!sending.current) close()
  }

  return (
    <ModalShell
      onClose={cancel}
      ariaLabelledBy={titleId}
      maxWidth="max-w-sm"
      className="mx-3 w-full p-4 max-h-[calc(100dvh-1.5rem)] overflow-y-auto"
    >
      <form
        className="space-y-3"
        onSubmit={event => {
          event.preventDefault()
          void save()
        }}
      >
        <div>
          <h2 id={titleId} className="font-semibold">
            {t('map.locationMenu.newTag')}
          </h2>
          <p className="select-text font-mono text-sm text-neutral-500 dark:text-neutral-400">
            {formatMapCoordinates(point)}
          </p>
        </div>
        <LocationTagFields
          name={name}
          color={color}
          onNameChange={value => {
            if (sending.current) return
            setName(value)
            if (error === 'conflict') setError(null)
          }}
          onColorChange={setColor}
          disabled={saving}
          nameError={error === 'conflict' ? t('map.locationMenu.tagConflict') : undefined}
          placeholder={t('map.locationTags.locationNamePlaceholder')}
        />
        {error && error !== 'conflict' && (
          <p role="alert" className="text-sm text-red-600 dark:text-red-400">
            {error === 'uncertain' ? t('map.locationMenu.tagUncertain') : t('map.locationMenu.tagError')}
          </p>
        )}
        <div className="flex flex-wrap justify-end gap-2">
          <button
            type="button"
            onClick={cancel}
            disabled={saving}
            className="px-3 py-1.5 rounded-lg text-sm border border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('common.cancel')}
          </button>
          <button
            type="submit"
            disabled={saving || !name.trim()}
            className="px-3 py-1.5 rounded-lg text-sm font-medium text-white bg-accent-DEFAULT hover:bg-accent-600 disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
          >
            {saving ? t('common.saving') : t('map.locationMenu.createTag')}
          </button>
        </div>
        <TagListStatus status={tagListStatus} disabled={saving} />
        <NearbyLocationTags
          point={point}
          locationTags={locationTags}
          dirty={dirty}
          saving={saving}
          openExisting={id => {
            if (!sending.current) openExisting(id)
          }}
        />
      </form>
    </ModalShell>
  )
}

function NearbyLocationTags({
  point,
  locationTags,
  openExisting,
  dirty,
  saving,
}: Pick<Props, 'point' | 'locationTags' | 'openExisting'> & { dirty: boolean; saving: boolean }) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const actionId = useId()
  const nearby = useMemo(() => findNearbyLocationTags(point.lat, point.lng, locationTags), [point, locationTags])
  if (!nearby.length) return null
  return (
    <section className="border-t border-neutral-200 dark:border-neutral-700 pt-3">
      <h3 className="text-sm font-medium">{t('map.locationMenu.nearbyTags')}</h3>
      <p id={actionId} className="text-xs text-neutral-600 dark:text-neutral-400">
        {dirty ? t('map.locationMenu.discardAndOpenTag') : t('map.locationMenu.openTag')}
      </p>
      <ul className="mt-1 max-h-44 overflow-y-auto">
        {nearby.map(({ tag, distanceM }) => (
          <li key={tag.id}>
            <button
              type="button"
              disabled={saving}
              aria-describedby={actionId}
              onClick={() => openExisting(tag.id)}
              className="flex items-center gap-2 w-full text-left text-sm px-2 py-2 rounded-lg hover:bg-neutral-100 dark:hover:bg-neutral-800 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              <span
                className="size-3 rounded-full shrink-0 border border-black/10 dark:border-white/20"
                style={{ backgroundColor: safeCssColor(tag.color, DEFAULT_TAG_COLOR) }}
              />
              <span className="flex-1 [overflow-wrap:anywhere]">{tag.name}</span>
              <span className="shrink-0 text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                {formatDistanceCompact(distanceM)}
              </span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  )
}
