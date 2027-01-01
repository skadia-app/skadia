import { useRef } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import {
  ChevronDown,
  Download,
  Globe,
  Map as MapIcon,
  MoreHorizontal,
  Pencil,
  RefreshCw,
  Route,
  Trash2,
  type LucideIcon,
} from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from 'react-router-dom'
import { deleteSegment, exportSegment, isImportedLift, type Segment } from '@/api/segments'
import { Spinner } from '@/components/ui/Spinner'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useCapabilities } from '@/hooks/useCapabilities'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { usePublishSegment } from '@/hooks/usePublishSegment'
import { useSegmentRecalculation } from '@/hooks/useSegmentRecalculation'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { useModal } from '@/lib/modal'
import { useToast } from '@/lib/toast'
import { cn, triggerBlobDownload } from '@/lib/utils'
import { invalidateSegmentResults } from '@/lib/valueCheckInvalidation'
import { FavoriteButton } from './FavoriteButton'
import { headerButtonClass } from './headerButton'

export interface SegmentViewer {
  user_id: string
  is_admin?: boolean
}

export interface SegmentActionMenusProps {
  segment: Segment
  viewer?: SegmentViewer | null
  onEditDetails: () => void
  onEditCourse: () => void
}

interface Entry {
  key: string
  label: string
  icon: LucideIcon
  run: () => void
  title?: string
  disabled?: boolean
  busy?: boolean
  danger?: boolean
}

export function SegmentActionMenus(props: SegmentActionMenusProps) {
  const { segment } = props
  const { t } = useTranslation()
  const navigate = useNavigate()
  const roomy = useMediaQuery('(min-width: 40rem)', true)
  const recalculation = useSegmentRecalculation(props.viewer?.user_id)
  const edit = useEditEntries(props, recalculation)
  const exports = useExportEntries(segment)
  const openMap: Entry = {
    key: 'map',
    label: t('segmentDetail.actions.openMap'),
    icon: MapIcon,
    run: () => navigate('/map', { state: { activateSegmentsOverlay: true } }),
  }

  // A single entry is a button that shows the running calculation itself.
  const showsRun = (entries: Entry[]) =>
    recalculation.isRecomputing(segment.id) && !(entries.length === 1 && entries[0].busy)

  if (!roomy) {
    const all = [openMap, ...edit, ...exports]
    return (
      <Row isRecalculating={showsRun(all)}>
        <FavoriteButton segmentId={segment.id} iconOnly />
        <ActionMenu
          label={t('segmentDetail.header.more')}
          icon={MoreHorizontal}
          iconOnly
          entries={[...all.filter(entry => !entry.danger), ...all.filter(entry => entry.danger)]}
        />
      </Row>
    )
  }
  return (
    <Row isRecalculating={showsRun(edit)}>
      <FavoriteButton segmentId={segment.id} />
      <ActionButton entry={openMap} />
      <ActionMenu label={t('segmentDetail.actions.edit')} icon={Pencil} entries={edit} />
      <ActionMenu label={t('segmentDetail.header.export')} icon={Download} entries={exports} />
    </Row>
  )
}

/** Says in front of the buttons that the times are being recalculated. */
function Row({ isRecalculating, children }: { isRecalculating: boolean; children: React.ReactNode }) {
  const { t } = useTranslation()
  return (
    <div className="flex flex-wrap items-center justify-end gap-2">
      {isRecalculating && (
        <span role="status" className="flex items-center gap-1.5 text-xs text-accent-DEFAULT">
          <Spinner className="h-3.5 w-3.5" />
          {t('segmentDetail.header.recalculating')}
        </span>
      )}
      {children}
    </div>
  )
}

function ActionButton({ entry }: { entry: Entry }) {
  const Icon = entry.icon
  return (
    <button
      type="button"
      onClick={entry.run}
      disabled={entry.disabled}
      title={entry.title}
      className={cn(headerButtonClass(entry.busy), entry.danger && 'text-red-600 dark:text-red-400')}
    >
      <Icon size={14} className={entry.busy ? 'animate-spin' : undefined} aria-hidden="true" />
      {entry.label}
    </button>
  )
}

function ActionMenu({
  label,
  icon: Icon,
  iconOnly,
  entries,
}: {
  label: string
  icon: LucideIcon
  iconOnly?: boolean
  entries: Entry[]
}) {
  // Runs once the menu is closed, so a dialog it opens can give the focus back to the button.
  const chosen = useRef<(() => void) | null>(null)
  if (entries.length === 0) return null
  if (entries.length === 1) return <ActionButton entry={entries[0]} />
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild>
        <button
          type="button"
          aria-label={iconOnly ? label : undefined}
          title={iconOnly ? label : undefined}
          className={headerButtonClass(false, iconOnly)}
        >
          <Icon size={iconOnly ? 16 : 14} aria-hidden="true" />
          {!iconOnly && (
            <>
              {label}
              <ChevronDown size={14} aria-hidden="true" />
            </>
          )}
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        className="max-w-[calc(100vw-2rem)]"
        onCloseAutoFocus={() => {
          chosen.current?.()
          chosen.current = null
        }}
      >
        {entries.map(entry => (
          <MenuEntry key={entry.key} entry={entry} onChoose={() => (chosen.current = entry.run)} />
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function MenuEntry({ entry, onChoose }: { entry: Entry; onChoose: () => void }) {
  const Icon = entry.icon
  return (
    <>
      {entry.danger && <DropdownMenuSeparator />}
      <DropdownMenuItem
        disabled={entry.disabled}
        title={entry.title}
        onSelect={onChoose}
        className={cn(
          'py-2 text-sm data-[disabled]:opacity-50 data-[disabled]:cursor-not-allowed',
          entry.danger && 'text-red-600 dark:text-red-400',
        )}
      >
        <Icon size={14} className={cn('shrink-0', entry.busy && 'animate-spin')} aria-hidden="true" />
        {entry.label}
      </DropdownMenuItem>
    </>
  )
}

function useEditEntries(
  { segment, viewer, onEditDetails, onEditCourse }: SegmentActionMenusProps,
  recalculation: ReturnType<typeof useSegmentRecalculation>,
): Entry[] {
  const { t } = useTranslation()
  const { data: capabilities } = useCapabilities()
  const { askToPublish, canPublish, isPublishing } = usePublishSegment()
  const askToDelete = useDeleteSegment(segment.id)
  const imported = isImportedLift(segment)
  const owner = !!viewer && viewer.user_id === segment.created_by
  const canManage = !imported && (owner || !!viewer?.is_admin)
  const entries: Entry[] = []

  if (canManage) {
    entries.push({ key: 'details', label: t('segmentDetail.header.details'), icon: Pencil, run: onEditDetails })
  }
  if (segment.course_editable && owner) {
    entries.push({ key: 'course', label: t('segmentEditor.titles.course'), icon: Route, run: onEditCourse })
  }
  if (featureAvailable(capabilities, 'segment_recompute') && !imported) {
    const busy = recalculation.isRecomputing(segment.id)
    entries.push({
      key: 'recompute',
      label: busy ? t('segmentDetail.header.recalculating') : t('segmentDetail.actions.recompute'),
      title: t('segmentDetail.actions.recomputeTitle'),
      icon: RefreshCw,
      run: () => recalculation.start(segment.id),
      disabled: busy,
      busy,
    })
  }
  if (featureAvailable(capabilities, 'segment_publish') && segment.visibility !== 'public' && canPublish(segment)) {
    entries.push({
      key: 'publish',
      label: t('segmentDetail.actions.publish'),
      icon: Globe,
      run: () => askToPublish(segment),
      disabled: isPublishing,
    })
  }
  if (canManage) {
    entries.push({
      key: 'delete',
      label: t('segmentDetail.actions.delete'),
      icon: Trash2,
      run: askToDelete,
      danger: true,
    })
  }
  return entries
}

function useDeleteSegment(segmentId: string) {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { openModal } = useModal()
  const { addToast } = useToast()
  const { mutate } = useMutation({
    mutationFn: () => deleteSegment(segmentId),
    onSuccess: () => {
      invalidateSegmentResults(queryClient)
      navigate('/segments')
    },
    onError: () => addToast({ type: 'error', title: t('segmentDetail.toasts.deleteFailed'), duration: 0 }),
  })
  return () =>
    openModal({
      title: t('segmentDetail.modals.deleteTitle'),
      message: t('segmentDetail.modals.deleteMessage'),
      buttons: [
        { label: t('common.cancel'), variant: 'default', onClick: () => {} },
        { label: t('segmentDetail.actions.delete'), variant: 'destructive', onClick: () => mutate() },
      ],
    })
}

function useExportEntries(segment: Segment): Entry[] {
  const { t } = useTranslation()
  const { addToast } = useToast()
  // Without a version valid today there is no line to export.
  if (!segment.track_geojson) return []

  const save = async (format: 'gpx' | 'geojson') => {
    try {
      const { blob, filename } = await exportSegment(segment.id, format)
      triggerBlobDownload(blob, filename ?? `segment.${format}`)
    } catch (err) {
      console.error('Segment export failed', err)
      addToast({
        type: 'error',
        title: t('segmentDetail.toasts.exportFailedTitle'),
        message: t('segmentDetail.toasts.exportFailedMessage'),
        duration: 0,
      })
    }
  }
  const entry = (format: 'gpx' | 'geojson', name: string): Entry => ({
    key: format,
    label: t('segmentDetail.actions.exportAs', { format: name }),
    icon: Download,
    run: () => save(format),
  })
  return [entry('gpx', 'GPX'), entry('geojson', 'GeoJSON')]
}
