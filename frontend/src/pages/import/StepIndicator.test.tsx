import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'

import { i18n } from '@/i18n/i18n'
import { StepIndicator } from './ExportImportPhases'

it('marks the current step and leaves the other names to wider screens', async () => {
  await i18n.changeLanguage('en')
  const { container } = render(<StepIndicator phase="config" />)
  const current = container.querySelectorAll('[aria-current="step"]')
  expect(current).toHaveLength(1)
  expect(current[0]).toHaveTextContent('Configure')
  expect(screen.getByText('Configure')).not.toHaveClass('max-sm:sr-only')
  expect(screen.getByText('Analyze')).toHaveClass('max-sm:sr-only')
  expect(screen.getByText('Import')).toHaveClass('max-sm:sr-only')
})
