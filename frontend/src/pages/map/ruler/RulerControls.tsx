import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Check, Crosshair, Mountain, Ruler, Trash2, X } from 'lucide-react'
import ConfirmModal from '@/components/ConfirmModal'
import { UndoRedoButtons } from '@/components/shared/UndoRedoButtons'
import { formatMapCoordinates } from '@/lib/mapCoordinates'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { cn } from '@/lib/utils'
import { hasThreePoints } from './geometry'
import type { Leg, Point } from './types'
import type { RulerEditor } from './useRulerEditor'
import { WayPicker, type useWayChoices } from './WayPicker'

const button =
  'inline-flex shrink-0 items-center justify-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs font-medium min-h-8 pointer-coarse:min-h-11 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed focus-visible:outline-2 focus-visible:outline-accent-DEFAULT'
const secondary = button + ' border-neutral-300 dark:border-neutral-600 hover:bg-neutral-100 dark:hover:bg-neutral-800'
const primary = button + ' bg-accent-DEFAULT text-white border-transparent hover:bg-accent-600'
const selected = 'border-accent-DEFAULT bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 text-accent-DEFAULT'

interface ControlProps {
  editor: RulerEditor
  choices: ReturnType<typeof useWayChoices>
  legs: Leg[]
  crosshair: boolean
  target: Point | null
}

function ModeControls({ editor, choices }: Pick<ControlProps, 'editor' | 'choices'>) {
  const { t } = useTranslation()
  const { value } = editor
  const air = value.mode === 'air'
  const [notice, setNotice] = useState<'ways' | 'profile' | null>(null)
  const [accepted, setAccepted] = useState({ ways: !!value.profile, profile: value.elevation })
  const profile = value.profile ?? choices.initial
  const { available, pickerProps } = choices
  const showPicker = !air || (!!value.profile && !available && pickerProps.choices.length > 0)
  function enable(option: 'ways' | 'profile') {
    if (option === 'ways' && (!profile || !available)) {
      setNotice(null)
      return
    }
    if (!accepted[option] && !notice) {
      setNotice(option)
      return
    }
    if (option === 'ways' && profile) editor.ways(profile)
    if (option === 'profile') editor.elevation(true)
    setAccepted({ ...accepted, [option]: true })
    setNotice(null)
  }
  return (
    <>
      <div className="flex items-center gap-1">
        <button
          type="button"
          className={cn(secondary, air && selected)}
          aria-pressed={air}
          onClick={() => {
            if (!air) editor.air()
          }}
        >
          {t('map.ruler.air')}
        </button>
        <button
          type="button"
          className={cn(secondary, !air && selected)}
          aria-pressed={!air}
          disabled={!available}
          onClick={() => {
            if (air) enable('ways')
          }}
        >
          {t('map.ruler.ways')}
        </button>
      </div>
      {pickerProps.pending && <span>{t('common.loading')}</span>}
      {!available && !pickerProps.pending && !showPicker && <span>{t('map.ruler.unavailable')}</span>}
      {showPicker && <WayPicker {...pickerProps} onChange={editor.ways} />}
      <button
        type="button"
        className={cn(secondary, value.elevation && selected)}
        aria-pressed={value.elevation}
        onClick={() => (value.elevation ? editor.elevation(false) : enable('profile'))}
      >
        <Mountain aria-hidden="true" className="size-4" />
        {t('map.ruler.profile')}
      </button>
      {notice && (
        <ConfirmModal
          title={t(notice === 'ways' ? 'map.ruler.ways' : 'map.ruler.profile')}
          message={t(notice === 'ways' ? 'map.ruler.wayNotice' : 'map.ruler.terrainNotice')}
          confirmClass="bg-accent-DEFAULT hover:bg-accent-600"
          onClose={() => setNotice(null)}
          onConfirm={() => enable(notice)}
        />
      )}
    </>
  )
}

function PointList({ editor, legs }: Pick<ControlProps, 'editor' | 'legs'>) {
  const { t } = useTranslation()
  const { formatDistanceCompact } = useUnitFormatters()
  const { value, selection } = editor
  return (
    <select
      aria-label={t('map.ruler.list')}
      className="min-w-0 max-w-full rounded-lg border border-neutral-300 bg-white dark:border-neutral-600 dark:bg-neutral-900 px-2 min-h-8 pointer-coarse:min-h-11"
      value={selection ? selection.kind + selection.index : ''}
      onChange={e => {
        const key = e.target.value
        if (!key) editor.finish()
        else if (key.startsWith('point')) editor.select({ kind: 'point', index: Number(key.slice(5)) })
        else editor.select({ kind: 'leg', index: Number(key.slice(3)) })
      }}
    >
      <option value="">{t('map.ruler.list')}</option>
      {value.points.flatMap((p, index) => {
        const leg = legs[index]
        const n = index + 1
        return [
          <option key={'p' + index} value={'point' + index}>
            {t('map.ruler.point', { n })} · {formatMapCoordinates(p)}
          </option>,
          leg && (
            <option key={'l' + index} value={'leg' + index}>
              {t('map.ruler.leg', { n })} · {leg.error ? '—' : leg.pending ? '…' : formatDistanceCompact(leg.length, 2)}
            </option>
          ),
        ]
      })}
    </select>
  )
}

export function RulerControls({ editor, legs, choices, crosshair, target }: ControlProps) {
  const { t } = useTranslation()
  const { value, selection, placement, correcting } = editor
  const { points, closed } = value
  const enough = hasThreePoints(points)
  return (
    <>
      <div className="flex flex-wrap gap-1.5 items-center">
        {placement && crosshair && (
          <button type="button" className={primary} disabled={!target} onClick={() => target && editor.place(target)}>
            <Crosshair className="size-4" aria-hidden="true" />
            {t('map.ruler.set')}
          </button>
        )}
        {correcting ? (
          <button type="button" className={secondary} onClick={editor.cancel}>
            {t('common.cancel')}
          </button>
        ) : (
          <>
            {placement && points.length >= 2 && (
              <button type="button" className={crosshair ? secondary : primary} onClick={editor.finish}>
                <Check className="size-4" aria-hidden="true" />
                {t('map.ruler.finish')}
              </button>
            )}
            {!placement && !closed && (
              <button type="button" className={primary} onClick={editor.resume}>
                {t('map.ruler.resume')}
              </button>
            )}
            {selection && (
              <>
                <button type="button" className={secondary} onClick={() => editor.correct(selection)}>
                  {t(selection.kind === 'point' ? 'map.ruler.move' : 'map.ruler.insert')}
                </button>
                {selection.kind === 'point' && (
                  <button type="button" className={secondary} onClick={() => editor.remove(selection.index)}>
                    {t('common.delete')}
                  </button>
                )}
                <button type="button" className={secondary} onClick={editor.finish}>
                  {t('map.ruler.deselect')}
                </button>
              </>
            )}
            {enough && (
              <button type="button" className={secondary} onClick={editor.ring}>
                {t(closed ? 'map.ruler.openRing' : 'map.ruler.closeRing')}
              </button>
            )}
          </>
        )}
        <UndoRedoButtons
          onUndo={editor.undo}
          onRedo={editor.redo}
          canUndo={editor.canUndo}
          canRedo={editor.canRedo}
          undoText={t('routePlanner.history.undo')}
          redoText={t('routePlanner.history.redo')}
        />
        {points.length > 0 && (
          <button type="button" className={secondary} onClick={editor.clear}>
            {t('common.reset')}
          </button>
        )}
        {!correcting && points.length > 0 && <PointList editor={editor} legs={legs} />}
      </div>
      <div className="flex flex-wrap gap-1.5 items-center">
        <ModeControls editor={editor} choices={choices} />
      </div>
    </>
  )
}

export function RulerActions({ editor }: { editor: RulerEditor }) {
  const { t } = useTranslation()
  return editor.active ? (
    <button
      type="button"
      className={secondary}
      onClick={editor.close}
      title={t('common.close')}
      aria-label={t('common.close')}
    >
      <X className="size-4" aria-hidden="true" />
    </button>
  ) : (
    <button
      type="button"
      className={secondary}
      onClick={editor.clear}
      title={t('map.ruler.clear')}
      aria-label={t('map.ruler.clear')}
    >
      <Trash2 className="size-4" aria-hidden="true" />
    </button>
  )
}

export function RulerButton({ open, disabled }: { open: () => void; disabled: boolean }) {
  const { t } = useTranslation()
  return (
    <button
      type="button"
      className={cn(
        secondary,
        'bg-white/90 dark:bg-neutral-800/90 text-neutral-700 dark:text-neutral-200 shadow-md backdrop-blur-sm',
      )}
      onClick={open}
      disabled={disabled}
      title={t('map.ruler.title')}
    >
      <Ruler aria-hidden="true" className="size-4" />
      <span className="max-sm:sr-only">{t('map.ruler.title')}</span>
    </button>
  )
}
