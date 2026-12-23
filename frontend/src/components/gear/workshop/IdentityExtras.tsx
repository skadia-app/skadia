import { useEffect, useId, useRef, type InputHTMLAttributes } from 'react'
import { ExternalLink, Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { WorkshopLink } from '@/api/workshop'
import {
  firstModelYear,
  gtinKey,
  identityCodeLabels,
  identityCodeProblem,
  identityCodeText,
  type IdentityCodeKey,
  lastModelYear,
  modelYearKey,
  partNumberMaxLength,
  withIdentityCode,
} from './identityCodes'
import { linkText, maxLinkLabel, maxLinks, maxLinkUrl, webLink } from './identityLinks'
import { fieldClass, linkButtonClass } from './controls'

/** A text input whose own check, beyond the native attributes, blocks the form it is in. */
function CheckedInput({ problem, ...props }: InputHTMLAttributes<HTMLInputElement> & { problem?: string }) {
  const ref = useRef<HTMLInputElement>(null)
  useEffect(() => {
    ref.current?.setCustomValidity(problem ?? '')
  }, [problem])
  return <input ref={ref} aria-invalid={problem ? true : undefined} {...props} />
}

/** Inputs for the catalog-wide codes of an item, checked as the server checks them. */
export function IdentityCodeFields({
  keys,
  attributes,
  onChange,
  inputClass,
}: {
  keys: readonly IdentityCodeKey[]
  attributes: Record<string, unknown>
  onChange: (attributes: Record<string, unknown>) => void
  inputClass: string
}) {
  return keys.map(key => (
    <CodeField key={key} code={key} attributes={attributes} onChange={onChange} inputClass={inputClass} />
  ))
}

function CodeField({
  code,
  attributes,
  onChange,
  inputClass,
}: {
  code: IdentityCodeKey
  attributes: Record<string, unknown>
  onChange: (attributes: Record<string, unknown>) => void
  inputClass: string
}) {
  const { t } = useTranslation()
  const id = useId()
  const max = lastModelYear()
  const problem = identityCodeProblem(code, attributes[code])
  const message =
    problem && t(`workshop.identity.problems.${problem}`, { min: firstModelYear, max, length: partNumberMaxLength })
  return (
    <div className="grid min-w-0 content-start gap-1" data-error="codes">
      <label className={fieldClass}>
        <span>{t(identityCodeLabels[code])}</span>
        <CheckedInput
          className={inputClass}
          value={identityCodeText(attributes, code)}
          problem={message || undefined}
          aria-describedby={message ? `${id}-problem` : undefined}
          spellCheck={false}
          {...(code === modelYearKey
            ? { type: 'number', min: firstModelYear, max, step: 1 }
            : code === gtinKey
              ? { inputMode: 'numeric' as const, maxLength: 14, autoComplete: 'off' }
              : { maxLength: partNumberMaxLength, autoComplete: 'off' })}
          onChange={event => onChange(withIdentityCode(attributes, code, event.target.value))}
        />
      </label>
      {message && (
        <p id={`${id}-problem`} className="text-xs text-rose-700 dark:text-rose-300">
          {message}
        </p>
      )}
    </div>
  )
}

/** An editable list of web pages about an item, each with an optional label. */
export function LinksEditor({
  links,
  onChange,
  inputClass,
}: {
  links: readonly WorkshopLink[]
  onChange: (links: WorkshopLink[]) => void
  inputClass: string
}) {
  const { t } = useTranslation()
  const id = useId()
  const set = (index: number, link: WorkshopLink) => onChange(links.map((item, i) => (i === index ? link : item)))
  return (
    <fieldset className="min-w-0 space-y-2" data-error="links">
      <legend className="mb-1 text-sm font-medium">{t('workshop.identity.links.title')}</legend>
      {links.map((link, index) => {
        const invalid = link.url.trim() !== '' && !webLink(link.url)
        const missing = link.url.trim() === '' && !!link.label?.trim()
        const problem = invalid
          ? t('workshop.identity.links.invalid')
          : missing
            ? t('workshop.identity.links.missing')
            : undefined
        return (
          <div key={index} className="space-y-1">
            <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,13rem),1fr))] gap-2">
              <label className={fieldClass}>
                <span>{t('workshop.identity.links.url')}</span>
                <CheckedInput
                  type="url"
                  inputMode="url"
                  className={inputClass}
                  value={link.url}
                  maxLength={maxLinkUrl}
                  placeholder="https://"
                  spellCheck={false}
                  problem={problem}
                  aria-describedby={problem ? `${id}-${index}` : undefined}
                  onChange={event => set(index, { ...link, url: event.target.value })}
                />
              </label>
              <label className={fieldClass}>
                <span>{t('workshop.identity.links.label')}</span>
                <input
                  className={inputClass}
                  value={link.label ?? ''}
                  maxLength={maxLinkLabel}
                  onChange={event => set(index, { ...link, label: event.target.value })}
                />
              </label>
            </div>
            {problem && (
              <p id={`${id}-${index}`} className="text-xs text-rose-700 dark:text-rose-300">
                {problem}
              </p>
            )}
            <button
              type="button"
              data-edits
              className={linkButtonClass}
              onClick={() => onChange(links.filter((_, i) => i !== index))}
            >
              {t('workshop.identity.links.remove')}
            </button>
          </div>
        )
      })}
      {links.length < maxLinks ? (
        <button type="button" className={linkButtonClass} onClick={() => onChange([...links, { url: '' }])}>
          <Plus aria-hidden className="size-4" />
          {t('workshop.identity.links.add')}
        </button>
      ) : (
        <p className="text-xs text-neutral-600 dark:text-neutral-400">
          {t('workshop.identity.links.limit', { count: maxLinks })}
        </p>
      )}
    </fieldset>
  )
}

/** Stored links as external links; an address that is not http or https stays plain text. */
export function LinkList({ links }: { links?: readonly WorkshopLink[] | null }) {
  const { t } = useTranslation()
  if (!links?.length) return null
  return (
    <section className="space-y-1 text-sm">
      <h3 className="font-medium">{t('workshop.identity.links.title')}</h3>
      <ul className="space-y-1">
        {links.map((link, index) => {
          const url = webLink(link.url)
          return (
            <li key={index} className="min-w-0 wrap-anywhere">
              {url ? (
                <a
                  href={url.href}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 text-accent-DEFAULT hover:underline"
                >
                  {linkText(link)}
                  <ExternalLink aria-hidden className="size-3.5 shrink-0" />
                  <span className="sr-only">{t('workshop.identity.links.newTab')}</span>
                </a>
              ) : (
                <span>{linkText(link)}</span>
              )}
            </li>
          )
        })}
      </ul>
    </section>
  )
}
