import { Fragment, useState, useMemo, useEffect, useRef } from 'react'
import type { OptionValue } from '@/lib/generatedGearSchema'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { gearSchemaLabel, isPersonalKey } from '@/lib/gearSchemaHelpers'
import { useTranslation } from 'react-i18next'
import { inputClass } from '../workshop/controls'
import { cn } from '@/lib/utils'

/**
 * Neighbouring options with the same heading are listed below it, and the detail stands under the name to tell options
 * of the same name apart. The search finds options by both and by keywords that are not shown.
 */
export type DisplayOptionValue = OptionValue & {
  displayLabel?: string
  heading?: string
  detail?: string
  keywords?: readonly string[]
}

export interface SearchableEnumInputProps {
  id?: string
  value: string
  options: DisplayOptionValue[]
  onChange: (value: string) => void
  /** When true, freetext values not in the options list are accepted */
  allowFreeText?: boolean
  placeholder?: string
  disabled?: boolean
  required?: boolean
  /** Id of the message that explains why the value is refused. */
  errorId?: string
  /** The height of the fields in the gear forms; without it the higher one of the settings. */
  compact?: boolean
}

export default function SearchableEnumInput({
  id,
  value,
  options,
  onChange,
  allowFreeText = false,
  placeholder,
  disabled = false,
  required,
  errorId,
  compact = false,
}: SearchableEnumInputProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const strings = {
    searchPlaceholder: t('gearZones.searchableEnumInput.searchPlaceholder'),
    noResults: t('gearZones.searchableEnumInput.noResults'),
    customValueLabel: (value: string) => t('gearZones.searchableEnumInput.customValueLabel', { value }),
  }
  const inputId = id ?? 'searchable-enum-input'
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [activeIndex, setActiveIndex] = useState(-1)
  const listRef = useRef<HTMLDivElement>(null)
  const containerRef = useRef<HTMLDivElement>(null)
  const pressed = useRef(false)

  // Sync query with externally-controlled value label
  const selectedOption = options.find(o => o.key === value)
  const displayValue = selectedOption ? schemaOptionLabel(selectedOption, language) : value
  const resolvedPlaceholder = placeholder ?? strings.searchPlaceholder

  useEffect(() => {
    if (!open) setQuery(displayValue)
  }, [open, displayValue])

  useEffect(() => {
    if (!open) return
    pressed.current = false
    const press = () => (pressed.current = true)
    const release = () => (pressed.current = false)
    document.addEventListener('mousedown', press, true)
    document.addEventListener('mouseup', release, true)
    return () => {
      document.removeEventListener('mousedown', press, true)
      document.removeEventListener('mouseup', release, true)
    }
  }, [open])

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase()
    if (!needle || query === displayValue) return options
    const found = options.flatMap(option => {
      const rank = matchRank(option, needle, language)
      return rank === undefined ? [] : [{ option, rank }]
    })
    // The best match leads, and what stands below the same heading stays together.
    const best = new Map<string | undefined, number>()
    for (const { option, rank } of found)
      best.set(option.heading, Math.min(rank, best.get(option.heading) ?? Number.POSITIVE_INFINITY))
    const groups = [...best.keys()]
    return found
      .sort(
        (a, b) =>
          best.get(a.option.heading)! - best.get(b.option.heading)! ||
          groups.indexOf(a.option.heading) - groups.indexOf(b.option.heading) ||
          a.rank - b.rank,
      )
      .map(({ option }) => option)
  }, [options, query, displayValue, language])

  // Whether the current query is a custom value (not matching any option key or label exactly)
  const isCustomValue =
    allowFreeText &&
    query.trim() !== '' &&
    query !== displayValue &&
    !options.some(o => optionMatchesQuery(o, query.trim(), language))

  const totalItems = filtered.length + (isCustomValue ? 1 : 0)

  function choose(optKey: string) {
    onChange(optKey)
    setOpen(false)
  }

  function chooseCustom() {
    if (!allowFreeText) return
    const custom = query.trim()
    if (!custom) return
    onChange(custom)
    setOpen(false)
  }

  /** The one option that the typed text names exactly, with or without its synonyms, or the only option left. */
  function typedOption(onlyMatch: boolean) {
    const typed = query.trim().toLowerCase()
    if (!typed || query === displayValue) return undefined
    const exact = options.filter(o =>
      [o.key, optionLabel(o, language), schemaOptionLabel(o, language)].some(name => name.toLowerCase() === typed),
    )
    if (exact.length) return exact.length === 1 ? exact[0] : undefined
    return onlyMatch && filtered.length === 1 ? filtered[0] : undefined
  }

  function handleKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
    if (!open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        setOpen(true)
        e.preventDefault()
      }
      return
    }

    if (e.key === 'Escape') {
      // Closes the list only, not the dialog around it.
      e.stopPropagation()
      setQuery('')
      setOpen(false)
      return
    }

    if (e.key === 'ArrowDown') {
      e.preventDefault()
      setActiveIndex(prev => Math.min(prev + 1, totalItems - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setActiveIndex(prev => Math.max(prev - 1, 0))
    } else if (e.key === 'Enter' || e.key === 'Tab') {
      if (activeIndex >= 0) {
        e.preventDefault()
        if (activeIndex < filtered.length) {
          choose(filtered[activeIndex].key)
        } else {
          chooseCustom()
        }
      } else if (e.key === 'Enter') {
        // An open list never submits the form with the value before the search.
        e.preventDefault()
        const typed = typedOption(true)
        if (typed) choose(typed.key)
        else if (isCustomValue) chooseCustom()
      }
    }
  }

  return (
    <div
      ref={containerRef}
      className="relative font-normal"
      onBlur={e => {
        const next = e.relatedTarget as Node | null
        if (!next || !containerRef.current?.contains(next)) {
          const typed = open && typedOption(false)
          // A new value can move the page, e.g. show the fields of a type. The button being
          // pressed stays under the pointer until it is released.
          if (typed && pressed.current)
            document.addEventListener('mouseup', () => onChange(typed.key), { once: true, capture: true })
          else if (typed) onChange(typed.key)
          setOpen(false)
          setActiveIndex(-1)
        }
      }}
    >
      <input
        id={inputId}
        role="combobox"
        aria-expanded={open}
        aria-controls={`${inputId}-listbox`}
        aria-autocomplete="list"
        aria-activedescendant={open && activeIndex >= 0 ? `${inputId}-option-${activeIndex}` : undefined}
        type="text"
        value={open ? query : displayValue}
        disabled={disabled}
        required={required}
        aria-invalid={!!errorId || undefined}
        aria-describedby={errorId}
        placeholder={resolvedPlaceholder}
        onFocus={() => {
          setQuery('')
          setOpen(true)
          setActiveIndex(-1)
        }}
        onClick={() => {
          if (open) return
          setQuery('')
          setOpen(true)
          setActiveIndex(-1)
        }}
        onChange={e => {
          setQuery(e.target.value)
          setActiveIndex(-1)
          setOpen(true)
        }}
        onKeyDown={handleKeyDown}
        className={compact ? inputClass : cn(inputClass, 'px-3 py-2')}
      />
      {open && (
        <div
          ref={listRef}
          id={`${inputId}-listbox`}
          role="listbox"
          className="absolute z-30 mt-1 max-h-64 w-full overflow-y-auto rounded-lg border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 shadow-lg"
        >
          {filtered.length > 0 ? (
            filtered.map((opt, idx) => (
              <Fragment key={opt.key}>
                {opt.heading && opt.heading !== filtered[idx - 1]?.heading && (
                  <div
                    role="presentation"
                    className="px-3 pt-3 pb-1 text-xs font-semibold text-neutral-500 dark:text-neutral-400"
                  >
                    {opt.heading}
                  </div>
                )}
                <button
                  id={`${inputId}-option-${idx}`}
                  type="button"
                  role="option"
                  aria-selected={opt.key === value}
                  onMouseDown={e => e.preventDefault()}
                  onClick={() => choose(opt.key)}
                  className={`block w-full px-3 py-2 text-left text-sm text-neutral-800 dark:text-neutral-100 cursor-pointer ${
                    activeIndex === idx
                      ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                      : 'hover:bg-neutral-100 dark:hover:bg-neutral-800'
                  }`}
                >
                  {optionLabel(opt, language)}
                  {opt.detail && (
                    <span className="block text-xs text-neutral-600 dark:text-neutral-300">{opt.detail}</span>
                  )}
                </button>
              </Fragment>
            ))
          ) : !isCustomValue ? (
            <div className="px-3 py-2 text-sm text-neutral-400">{strings.noResults}</div>
          ) : null}
          {isCustomValue && (
            <button
              id={`${inputId}-option-${filtered.length}`}
              type="button"
              role="option"
              aria-selected={false}
              onMouseDown={e => e.preventDefault()}
              onClick={chooseCustom}
              className={`block w-full px-3 py-2 text-left text-sm text-neutral-600 dark:text-neutral-300 italic cursor-pointer ${
                activeIndex === filtered.length
                  ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                  : 'hover:bg-neutral-100 dark:hover:bg-neutral-800'
              }`}
            >
              {strings.customValueLabel(query.trim())}
            </button>
          )}
        </div>
      )}
    </div>
  )
}

/**
 * How well an option answers a search, 0 best: its name, the start of the name, the start of a word in it, any part of
 * it, else what else is known about the option. Undefined if nothing matches.
 */
function matchRank(option: DisplayOptionValue, needle: string, language: ReturnType<typeof supportedLanguageFrom>) {
  const label = optionLabel(option, language).toLowerCase()
  const names = [label, schemaOptionLabel(option, language).toLowerCase()]
  if (names.includes(needle)) return 0
  if (names.some(name => name.startsWith(needle))) return 1
  if (label.split(/[^\p{L}\p{N}]+/u).some(word => word.startsWith(needle))) return 2
  if (label.includes(needle)) return 3
  // The random keys of own entries would match by chance.
  const key = isPersonalKey(option.key) ? '' : option.key
  const others = [key, option.heading ?? '', option.detail ?? '', ...(option.keywords ?? [])]
  return others.some(text => text.toLowerCase().includes(needle)) ? 4 : undefined
}

function optionLabel(option: DisplayOptionValue, language: ReturnType<typeof supportedLanguageFrom>): string {
  return option.displayLabel ?? schemaOptionLabel(option, language)
}

function schemaOptionLabel(option: DisplayOptionValue, language: ReturnType<typeof supportedLanguageFrom>): string {
  return gearSchemaLabel(option, language)
}

function optionMatchesQuery(
  option: DisplayOptionValue,
  query: string,
  language: ReturnType<typeof supportedLanguageFrom>,
): boolean {
  return (
    option.key === query || optionLabel(option, language) === query || schemaOptionLabel(option, language) === query
  )
}
