import { useState } from 'react'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { SUPPORTED_LANGUAGES } from '@/i18n/languages'
import LLMModelFields, { type LLMModelValues } from './LLMModelFields'

function ModelFieldsExample({
  showReasoningEffort = true,
  isLoadingModels = false,
  canLoadModels = true,
  modelLoadError = null,
}: {
  showReasoningEffort?: boolean
  isLoadingModels?: boolean
  canLoadModels?: boolean
  modelLoadError?: string | null
}) {
  const [values, setValues] = useState<LLMModelValues>({ modelName: 'saved-model', contextWindow: '', effort: null })
  const [dropdown, setDropdown] = useState(false)
  const [loaded, setLoaded] = useState(false)
  return (
    <LLMModelFields
      values={values}
      onChange={changes => setValues(current => ({ ...current, ...changes }))}
      showReasoningEffort={showReasoningEffort}
      modelPlaceholder="model-name"
      discoveredModels={loaded ? [{ name: 'first-model', display_name: 'First model' }, { name: 'second-model' }] : []}
      useModelDropdown={dropdown}
      onToggleModelDropdown={() => setDropdown(current => !current)}
      onLoadModels={() => {
        setLoaded(true)
        setDropdown(true)
      }}
      isLoadingModels={isLoadingModels}
      canLoadModels={canLoadModels}
      modelLoadError={modelLoadError}
    />
  )
}

describe('LLMModelFields', () => {
  it('keeps the typed model when switching between manual input and the discovered list', async () => {
    const user = userEvent.setup()
    render(<ModelFieldsExample />)

    const manual = screen.getByRole('textbox', { name: 'Modell' })
    expect(manual).toHaveAttribute('placeholder', 'model-name')
    await user.clear(manual)
    await user.type(manual, 'custom-model')
    await user.click(screen.getByRole('button', { name: 'Modelle laden' }))

    const select = screen.getByRole('combobox', { name: 'Modell' })
    expect(select).toHaveValue('custom-model')
    expect(
      within(select)
        .getAllByRole('option')
        .map(option => option.textContent),
    ).toEqual(['Modell auswählen', 'custom-model', 'First model (first-model)', 'second-model'])
    await user.selectOptions(select, 'first-model')
    await user.click(screen.getByRole('button', { name: 'Manuell eingeben' }))
    expect(screen.getByRole('textbox', { name: 'Modell' })).toHaveValue('first-model')
    await user.click(screen.getByRole('button', { name: 'Aus Liste wählen' }))
    expect(within(screen.getByRole('combobox', { name: 'Modell' })).getAllByRole('option')).toHaveLength(3)
  })

  it('focuses the active model control when its visible label is clicked', async () => {
    const user = userEvent.setup()
    render(<ModelFieldsExample />)

    const label = screen.getByText('Modell', { selector: 'label' })
    const manual = screen.getByRole('textbox', { name: 'Modell' })
    await user.click(label)
    expect(manual).toHaveFocus()

    await user.click(screen.getByRole('button', { name: 'Modelle laden' }))
    const dropdown = screen.getByRole('combobox', { name: 'Modell' })
    await user.click(label)
    expect(dropdown).toHaveFocus()
  })

  it('focuses the matching context field when more than one model form is shown', async () => {
    const user = userEvent.setup()
    render(
      <>
        <ModelFieldsExample />
        <ModelFieldsExample />
      </>,
    )
    const labels = screen.getAllByText('Kontextfenster', { selector: 'label' })
    const contexts = screen.getAllByRole('spinbutton', { name: 'Kontextfenster' })
    for (let index = 0; index < labels.length; index += 1) {
      await user.click(labels[index])
      expect(contexts[index]).toHaveFocus()
    }
  })

  it('edits the context window and reasoning effort without changing the model', async () => {
    const user = userEvent.setup()
    render(<ModelFieldsExample />)

    const contextWindow = screen.getByRole('spinbutton', { name: 'Kontextfenster' })
    expect(contextWindow).toHaveAttribute('min', '1024')
    expect(contextWindow).toHaveAttribute('max', '2000000')
    expect(contextWindow).toHaveAttribute('step', '1024')
    expect(contextWindow).toHaveAttribute('placeholder', 'z. B. 32768')
    await user.type(contextWindow, '24576')
    expect(contextWindow).toHaveValue(24576)
    const effort = screen.getByRole('combobox', { name: 'Denkaufwand' })
    expect(effort).toHaveValue('')
    await user.selectOptions(effort, 'high')
    expect(effort).toHaveValue('high')
    await user.selectOptions(effort, '')
    expect(effort).toHaveValue('')
    expect(screen.getByRole('textbox', { name: 'Modell' })).toHaveValue('saved-model')
  })

  it('omits reasoning effort when requested while keeping context and model inputs', () => {
    render(<ModelFieldsExample showReasoningEffort={false} />)
    expect(screen.queryByRole('combobox', { name: 'Denkaufwand' })).not.toBeInTheDocument()
    expect(screen.getByRole('spinbutton', { name: 'Kontextfenster' })).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Modell' })).toBeInTheDocument()
  })

  it.each([
    { isLoadingModels: true, canLoadModels: true },
    { isLoadingModels: false, canLoadModels: false },
  ])('reflects discovery loading and availability: %o', props => {
    render(<ModelFieldsExample {...props} />)
    expect(
      screen.getByRole('button', {
        name: i18n.t(props.isLoadingModels ? 'common.loading' : 'llmSettings.actions.loadModels'),
      }),
    ).toBeDisabled()
    expect(screen.getByRole('textbox', { name: 'Modell' })).toHaveValue('saved-model')
  })

  it('shows discovery feedback next to the retained manual input', () => {
    render(<ModelFieldsExample modelLoadError="No models returned" />)
    expect(screen.getByText('No models returned')).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Modell' })).toHaveValue('saved-model')
  })

  it.each(SUPPORTED_LANGUAGES)('uses the active %s translations for labels and help', async language => {
    await i18n.changeLanguage(language)
    render(<ModelFieldsExample />)
    expect(screen.getByRole('textbox', { name: i18n.t('llmSettings.fields.model') })).toBeInTheDocument()
    expect(screen.getByRole('spinbutton', { name: i18n.t('llmSettings.fields.contextWindow') })).toBeInTheDocument()
    expect(screen.getByText(i18n.t('llmSettings.fields.contextWindowHint'))).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: i18n.t('llmSettings.run.effort') })).toBeInTheDocument()
  })
})
