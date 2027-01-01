import { useId, type Ref } from 'react'
import { useTranslation } from 'react-i18next'
import ColorPicker from '@/components/ColorPicker'
import { tagColorPalette } from '@/lib/tagUtils'

export const DEFAULT_LOCATION_TAG_COLOR = tagColorPalette[0].color

interface LocationTagFieldsProps {
  name: string
  color: string
  onNameChange: (name: string) => void
  onColorChange: (color: string) => void
  placeholder: string
  compact?: boolean
  disabled?: boolean
  nameError?: string
  autoFocus?: boolean
  onEnter?: () => void
  inputRef?: Ref<HTMLInputElement>
}

export function LocationTagFields({
  name,
  color,
  onNameChange,
  onColorChange,
  placeholder,
  compact,
  disabled,
  nameError,
  autoFocus,
  onEnter,
  inputRef,
}: LocationTagFieldsProps) {
  const { t } = useTranslation()
  const errorId = useId()
  const input = (
    <input
      ref={inputRef}
      type="text"
      value={name}
      onChange={e => onNameChange(e.target.value)}
      onKeyDown={e => {
        if (e.key === 'Enter' && !e.nativeEvent.isComposing) onEnter?.()
      }}
      aria-label={placeholder}
      aria-invalid={Boolean(nameError)}
      aria-describedby={nameError ? errorId : undefined}
      placeholder={placeholder}
      autoFocus={autoFocus}
      disabled={disabled}
      className="w-full min-w-0 px-2.5 py-1.5 text-sm rounded-lg border border-neutral-300 dark:border-neutral-700 bg-transparent text-neutral-900 dark:text-neutral-100 outline-none focus:border-accent-DEFAULT disabled:opacity-50"
    />
  )
  const picker = disabled ? null : <ColorPicker value={color} onChange={onColorChange} />
  if (compact)
    return (
      <div className="flex items-center gap-2">
        {picker}
        {input}
      </div>
    )
  return (
    <>
      {input}
      {nameError && (
        <p role="alert" id={errorId} className="text-sm text-red-600 dark:text-red-400">
          {nameError}
        </p>
      )}
      <div role="group" aria-label={t('tagsPage.form.color')} className="flex items-center gap-1.5 flex-wrap">
        {tagColorPalette.map(({ color: c }) => (
          <button
            key={c}
            type="button"
            disabled={disabled}
            onClick={() => onColorChange(c)}
            aria-label={t('indoorAssign.selectColor', { color: c })}
            aria-pressed={color.toLowerCase() === c}
            className="w-5 h-5 rounded-full cursor-pointer aria-pressed:ring-2 aria-pressed:ring-accent-DEFAULT ring-offset-1 dark:ring-offset-neutral-900 disabled:cursor-not-allowed disabled:opacity-50"
            style={{ backgroundColor: c }}
          />
        ))}
        {picker}
      </div>
    </>
  )
}
