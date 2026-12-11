import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ReprocessScopeModal from '@/components/activity/ReprocessScopeModal'
import RecomputeModal from '@/components/RecomputeModal'
import { i18n } from '@/i18n/i18n'
import { VALUE_CHECK_SCOPE, WORKSHOP_SCOPE_KEYS } from '@/lib/reprocessScopes'
import {
  ScopeCheckboxList,
  analysisModuleDescriptionKeyForScope,
  analysisModuleLabelKeyForScope,
} from '../ScopeCheckboxList'

describe('ScopeCheckboxList module labels', () => {
  it('maps known scope keys to settings analysis modules', () => {
    expect(analysisModuleLabelKeyForScope('auto_title')).toBe('settingsPage.analysis.modules.auto_naming.label')
    expect(analysisModuleDescriptionKeyForScope('auto_title')).toBe(
      'settingsPage.analysis.modules.auto_naming.description',
    )
    expect(analysisModuleLabelKeyForScope('summits')).toBe('settingsPage.analysis.modules.summits.label')
  })

  it('uses localized unknown module labels instead of exposing raw scope keys', async () => {
    expect(analysisModuleLabelKeyForScope('private_backend_scope')).toBe('settingsPage.analysis.modules.unknown.label')
    expect(analysisModuleDescriptionKeyForScope('private_backend_scope')).toBe(
      'settingsPage.analysis.modules.unknown.description',
    )

    for (const locale of ['de', 'en', 'fr', 'it', 'es']) {
      await i18n.changeLanguage(locale)
      expect(i18n.exists('settingsPage.analysis.modules.unknown.label')).toBe(true)
      expect(i18n.exists('settingsPage.analysis.modules.unknown.description')).toBe(true)
      expect(i18n.t(analysisModuleLabelKeyForScope('private_backend_scope'))).not.toContain('private_backend_scope')
      expect(i18n.t(analysisModuleDescriptionKeyForScope('private_backend_scope'))).not.toContain(
        'private_backend_scope',
      )
    }
    await i18n.changeLanguage('de')
  })

  it('relabels scopes after a runtime language switch', async () => {
    render(<ScopeCheckboxList selected={new Set()} onToggle={() => {}} />)
    const key = 'reprocessScopes.items.streams.label'
    expect(screen.getByText(i18n.t(key))).toBeInTheDocument()

    await act(async () => {
      await i18n.changeLanguage('en')
    })

    expect(screen.getByText(i18n.t(key))).toBeInTheDocument()
    expect(screen.queryByText(i18n.t(key, { lng: 'de' }))).not.toBeInTheDocument()
  })
})

describe('ScopeCheckboxList workshop scopes and disabled keys', () => {
  const valueCheckLabel = () => i18n.t(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.label`)

  it('lists workshop-only scopes only when passed, after the other scopes', () => {
    const { rerender } = render(<ScopeCheckboxList selected={new Set()} onToggle={() => {}} />)
    expect(screen.queryByLabelText(valueCheckLabel())).not.toBeInTheDocument()

    rerender(<ScopeCheckboxList selected={new Set()} onToggle={() => {}} workshopScopes={WORKSHOP_SCOPE_KEYS} />)
    const boxes = screen.getAllByRole('checkbox')
    expect(boxes.at(-1)).toBe(screen.getByLabelText(valueCheckLabel()))
  })

  it('gives a workshop scope a heading, a visible explanation and room for a footer', () => {
    render(
      <ScopeCheckboxList
        selected={new Set()}
        onToggle={() => {}}
        workshopScopes={WORKSHOP_SCOPE_KEYS}
        workshopScopeFooter={key => <a href="#results">{`results of ${key}`}</a>}
      />,
    )
    const group = screen.getByRole('group', { name: i18n.t(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.heading`) })
    expect(group).toHaveTextContent(i18n.t(`reprocessScopes.items.${VALUE_CHECK_SCOPE}.description`))
    expect(within(group).getByLabelText(valueCheckLabel())).toBeInTheDocument()
    expect(within(group).getByRole('link', { name: `results of ${VALUE_CHECK_SCOPE}` })).toBeInTheDocument()
  })

  it('shows disabled scopes with their state and does not toggle them', () => {
    const onToggle = vi.fn()
    render(
      <ScopeCheckboxList selected={new Set(['streams'])} onToggle={onToggle} disabledKeys={new Set(['streams'])} />,
    )
    const streams = screen.getByLabelText(i18n.t('reprocessScopes.items.streams.label'))
    expect(streams).toBeChecked()
    expect(streams).toBeDisabled()
    expect(streams).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(streams)
    expect(onToggle).not.toHaveBeenCalled()

    const sensors = screen.getByLabelText(i18n.t('reprocessScopes.items.sensors.label'))
    expect(sensors).toBeEnabled()
    fireEvent.click(sensors)
    expect(onToggle).toHaveBeenCalledWith('sensors')
  })

  it('leaves the per-activity modals without the workshop scope and without disabled scopes', () => {
    const qc = new QueryClient()
    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <RecomputeModal activityIds={['a1']} onClose={() => {}} />
      </QueryClientProvider>,
    )
    fireEvent.click(screen.getByLabelText(i18n.t('activityActions.selectDetails')))
    expect(screen.getAllByRole('checkbox').length).toBeGreaterThan(5)
    expect(screen.queryByLabelText(valueCheckLabel())).not.toBeInTheDocument()
    expect(screen.getAllByRole('checkbox').every(box => !(box as HTMLInputElement).disabled)).toBe(true)
    unmount()

    render(<ReprocessScopeModal onConfirm={() => {}} onClose={() => {}} isPending={false} />)
    expect(screen.getAllByRole('checkbox').length).toBeGreaterThan(5)
    expect(screen.queryByLabelText(valueCheckLabel())).not.toBeInTheDocument()
    expect(screen.getAllByRole('checkbox').every(box => !(box as HTMLInputElement).disabled)).toBe(true)
  })
})
