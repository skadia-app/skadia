import { useState, useMemo, useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import type { GearTypeOption } from '@/lib/gearSchemaTypes'
import { fieldClass, inputClass } from '../workshop/controls'

export default function GearTypeSelect({
  label,
  value,
  options,
  placeholder,
  listboxLabel,
  onChange,
  onCustomValueChange,
  named,
}: {
  label: string
  value: string
  options: GearTypeOption[]
  placeholder: string
  listboxLabel: string
  onChange: (value: string) => void
  onCustomValueChange?: (value: string) => void
  /** The type with exactly this name, chosen when the field is left. */
  named: (text: string) => string | undefined
}) {
  const { t } = useTranslation()
  const inputId = `${label.toLowerCase()}-combobox`
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const selected = options.find(opt => opt.value === value)

  useEffect(() => {
    if (selected) setQuery(selected.label)
  }, [selected])

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase()
    if (!needle || selected?.label === query) return options
    // Type keys carry short forms the labels spell out, such as "mtb".
    return options.filter(
      opt => opt.label.toLowerCase().includes(needle) || opt.value.toLowerCase().split('.').includes(needle),
    )
  }, [options, query, selected])
  const customValue = selected?.label === query ? '' : query.trim()
  const exactOption = options.some(opt => opt.label.toLowerCase() === customValue.toLowerCase())
  const showCustomOption = customValue !== '' && !exactOption

  function choose(opt: GearTypeOption) {
    onChange(opt.value)
    onCustomValueChange?.('')
    setQuery(opt.label)
    setOpen(false)
  }

  function chooseCustom() {
    onChange('')
    onCustomValueChange?.(customValue)
    setQuery(customValue)
    setOpen(false)
  }

  return (
    <div
      className="relative"
      onBlur={e => {
        const nextFocus = e.relatedTarget as Node | null
        if (nextFocus && e.currentTarget.contains(nextFocus)) return
        const type = value ? undefined : named(query)
        if (type) {
          onChange(type)
          onCustomValueChange?.('')
        }
        setOpen(false)
      }}
    >
      <div className={fieldClass}>
        <label htmlFor={inputId}>{label} *</label>
        <input
          id={inputId}
          role="combobox"
          aria-label={label}
          aria-expanded={open}
          aria-controls={`${inputId}-listbox`}
          aria-autocomplete="list"
          value={query}
          onFocus={() => setOpen(true)}
          onClick={() => setOpen(true)}
          onKeyDown={e => {
            if (e.key === 'Escape') {
              setOpen(false)
              e.currentTarget.blur()
            }
          }}
          onChange={e => {
            const nextQuery = e.target.value
            setQuery(nextQuery)
            setOpen(true)
            if (value) onChange('')
            onCustomValueChange?.(nextQuery.trim())
          }}
          placeholder={placeholder}
          className={inputClass}
        />
      </div>
      {open && (
        <div
          id={`${inputId}-listbox`}
          role="listbox"
          aria-label={listboxLabel}
          className="absolute z-20 mt-1 max-h-64 w-full overflow-y-auto rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 shadow-lg"
        >
          {filtered.length > 0 || showCustomOption ? (
            <>
              {filtered.map(opt => (
                <button
                  key={opt.value}
                  type="button"
                  role="option"
                  aria-selected={opt.value === value}
                  onMouseDown={e => e.preventDefault()}
                  onClick={() => choose(opt)}
                  className="block w-full px-3 py-2 text-left text-sm text-neutral-800 dark:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
                >
                  {opt.label}
                </button>
              ))}
              {showCustomOption && (
                <button
                  type="button"
                  role="option"
                  aria-selected={false}
                  onMouseDown={e => e.preventDefault()}
                  onClick={chooseCustom}
                  className="block w-full px-3 py-2 text-left text-sm text-neutral-900 dark:text-neutral-100 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer"
                >
                  {t('gearPages.form.useCustomType', { value: customValue })}
                </button>
              )}
            </>
          ) : (
            <div className="px-3 py-2 text-sm text-neutral-400">{t('gearPages.form.noMatches')}</div>
          )}
        </div>
      )}
    </div>
  )
}
