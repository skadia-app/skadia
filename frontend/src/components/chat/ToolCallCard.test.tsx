import { readFileSync } from 'node:fs'
import '@testing-library/jest-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import de from '@/i18n/locales/de.json'
import en from '@/i18n/locales/en.json'
import es from '@/i18n/locales/es.json'
import fr from '@/i18n/locales/fr.json'
import itLocale from '@/i18n/locales/it.json'
import ToolCallCard from './ToolCallCard'

describe('ToolCallCard', () => {
  it.each(['invalid_input', 'route_preview_gone', 'sql_grouping', 'sql_row_size'] as const)(
    'shows the localized %s reason and hides technical summaries',
    reason => {
      render(
        <ToolCallCard
          call={{
            call_index: 1,
            tool: 'update_gear_metadata',
            outcome: 'failed',
            reason_code: reason,
            result: 'internal detail',
          }}
          active={false}
          waiting={false}
        />,
      )

      const toggle = screen.getByRole('button', { name: /update_gear_metadata.*Fehlgeschlagen/ })
      expect(toggle).toHaveAttribute('aria-expanded', 'false')
      fireEvent.click(toggle)
      expect(screen.getByText(de.chatPage.toolCard.reason[reason])).toBeInTheDocument()
      expect(screen.queryByText('internal detail')).not.toBeInTheDocument()
    },
  )

  it.each(Object.entries({ de, en, es, fr, it: itLocale }))(
    'explains an unavailable condition without preview data in %s',
    async (language, locale) => {
      const previous = i18n.language
      try {
        await i18n.changeLanguage(language)
        for (const reason of ['invalid_reference', 'legacy_time_of_day', 'source_unavailable', 'not_manual'] as const) {
          const card = render(
            <ToolCallCard
              call={{
                tool: 'dry_run_rule',
                outcome: 'succeeded',
                reason_code: reason,
                details_limited: true,
                coverage: 'unknown',
              }}
              active={false}
              waiting={false}
            />,
          )
          fireEvent.click(screen.getByRole('button', { name: /dry_run_rule/ }))
          expect(screen.getByText(locale.chatPage.toolCard.reason[reason])).toBeInTheDocument()
          expect(screen.getByText(locale.chatPage.toolCard.unknownScope)).toBeInTheDocument()
          expect(screen.getByRole('button')).toHaveTextContent(locale.chatPage.toolCard.changesUnchecked)
          card.unmount()
        }
      } finally {
        await i18n.changeLanguage(previous)
      }
    },
  )

  it.each(Object.entries({ de, en, es, fr, it: itLocale }))(
    'shows a change with an unproven outcome neither as failed nor as declined in %s',
    async (language, locale) => {
      const previous = i18n.language
      const { status, reason } = locale.chatPage.toolCard
      try {
        await i18n.changeLanguage(language)
        const card = render(
          <ToolCallCard
            call={{ call_index: 1, tool: 'bulk_tag_activities', outcome: 'unknown', reason_code: 'outcome_unknown' }}
            active={false}
            waiting={false}
          />,
        )
        const toggle = screen.getByRole('button')
        expect(toggle).toHaveTextContent(status.unknown)
        expect(toggle).not.toHaveTextContent(status.declined)
        expect(toggle).not.toHaveTextContent(status.failed)
        fireEvent.click(toggle)
        expect(screen.getByText(reason.outcome_unknown)).toBeInTheDocument()
        card.unmount()
      } finally {
        await i18n.changeLanguage(previous)
      }
    },
  )

  it.each(Object.entries({ de, en, es, fr, it: itLocale }))(
    'tells a simulated rule from a condition check in %s',
    async (language, locale) => {
      const previous = i18n.language
      const { changesSimulated, changesUnchecked } = locale.chatPage.toolCard
      try {
        await i18n.changeLanguage(language)
        for (const [view, reason, label] of [
          ['effects', undefined, changesSimulated],
          ['effects', 'source_unavailable', changesSimulated],
          ['effects', 'invalid_reference', changesUnchecked],
          ['effects', 'legacy_time_of_day', changesUnchecked],
          ['effects', 'not_manual', changesUnchecked],
          ['conditions', undefined, changesUnchecked],
          [undefined, undefined, changesUnchecked],
        ] as const) {
          const card = render(
            <ToolCallCard
              call={{ tool: 'dry_run_rule', args: { view }, outcome: 'succeeded', reason_code: reason }}
              active={false}
              waiting={false}
            />,
          )
          expect(screen.getByRole('button')).toHaveTextContent(label)
          card.unmount()
        }
      } finally {
        await i18n.changeLanguage(previous)
      }
    },
  )

  it('keeps the previous display when no reason_code is stored', () => {
    render(
      <ToolCallCard
        call={{
          call_index: 1,
          tool: 'update_gear_metadata',
          outcome: 'failed',
          result: 'hidden detail',
        }}
        active={false}
        waiting={false}
      />,
    )

    const button = screen.getByRole('button', { name: /update_gear_metadata.*Fehlgeschlagen/ })
    expect(button).toBeDisabled()
    expect(button).not.toHaveAttribute('aria-expanded')
  })

  // A calculated route that can only be shown says why, next to its result.
  it('knows every reason of the server for a route that cannot be saved', () => {
    const source = readFileSync('../services/api/internal/agent/tools/route_line.go', 'utf8')
    const codes = [...source.matchAll(/ routeObstacle = "(\w+)"/g)].map(match => match[1])
    expect(codes).toHaveLength(10)
    for (const reason_code of codes) {
      const { unmount } = render(
        <ToolCallCard
          call={{ call_index: 1, tool: 'plan_route', outcome: 'succeeded', reason_code, result: '{"distance_m":1200}' }}
          active={false}
          waiting={false}
        />,
      )
      fireEvent.click(screen.getByRole('button', { name: /plan_route/ }))
      const text = (de.chatPage.toolCard.reason as Record<string, string>)[reason_code]
      expect(screen.getByText(text)).toBeInTheDocument()
      expect(screen.getByText(/1200/)).toBeInTheDocument()
      unmount()
      for (const catalog of [en, fr, itLocale, es]) {
        expect((catalog.chatPage.toolCard.reason as Record<string, string>)[reason_code]).toBeTruthy()
      }
    }
  })

  it('provides invalid_input, route_preview_gone, sql_grouping and sql_row_size reason translations in all five locales', () => {
    for (const catalog of [de, en, fr, itLocale, es]) {
      expect(catalog.chatPage.toolCard.reason.invalid_input.trim().length).toBeGreaterThan(0)
      expect(catalog.chatPage.toolCard.reason.route_preview_gone.trim().length).toBeGreaterThan(0)
      expect(catalog.chatPage.toolCard.reason.sql_grouping.trim().length).toBeGreaterThan(0)
      expect(catalog.chatPage.toolCard.reason.sql_row_size.trim().length).toBeGreaterThan(0)
    }
  })
})
