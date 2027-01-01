import '@testing-library/jest-dom/vitest'
import { render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { ActivitySet } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import { StrengthSetsTable } from './StrengthSetsTable'

function activitySet(overrides: Partial<ActivitySet> = {}): ActivitySet {
  return {
    message_index: 1,
    set_type: 1,
    repetitions: 10,
    weight_kg: 100,
    exercise_categories: [0],
    ...overrides,
  }
}

describe('StrengthSetsTable', () => {
  afterEach(async () => {
    await i18n.changeLanguage('de')
  })

  it('names work sets and rests by the FIT set type', async () => {
    await i18n.changeLanguage('en')

    render(<StrengthSetsTable sets={[activitySet({ set_type: 1 }), activitySet({ set_type: 0 })]} />)

    const types = screen
      .getAllByRole('row')
      .slice(1)
      .map(row => within(row).getAllByRole('cell')[1].textContent)
    expect(types).toEqual(['Work set', 'Rest'])
  })

  it('names exercise categories by the FIT profile', async () => {
    await i18n.changeLanguage('en')
    const categories = [4, 30, 32, 33, 34, 35, 36, 46, 49, 53, 48]

    render(<StrengthSetsTable sets={categories.map(category => activitySet({ exercise_categories: [category] }))} />)

    for (const name of [
      'Chop',
      'Triceps extension',
      'Run',
      'Bike',
      'Cardio (sensors)',
      'Move',
      'Pose',
      'Sledgehammer',
      'Suspension training',
      'Outdoor bike',
      // A number the profile does not define stays a number.
      'Exercise #48',
    ]) {
      expect(screen.getByText(name)).toBeInTheDocument()
    }
  })

  it('keeps the first exercise and treats missing positions as unknown', () => {
    const sets = [
      activitySet({ exercise_categories: [7, -1], exercise_subtypes: [3, -1] }),
      activitySet({ exercise_categories: [-1, 7] }),
    ]
    render(<StrengthSetsTable sets={sets} />)
    expect(screen.getByText(i18n.t('activityDetail.strengthSets.exercises.curls'))).toBeInTheDocument()
    expect(screen.getByText(i18n.t('activityDetail.strengthSets.unknown'))).toBeInTheDocument()
  })

  it('keeps a rest without an exercise in the running block', async () => {
    await i18n.changeLanguage('en')
    const rest = { set_type: 0, exercise_categories: undefined }
    // -1 is how the FIT value for an unknown exercise is stored.
    const sets = [
      activitySet({ exercise_categories: [7] }),
      activitySet(rest),
      activitySet({ exercise_categories: [7] }),
    ]

    render(<StrengthSetsTable sets={[...sets, activitySet({ set_type: 0, exercise_categories: [-1] })]} />)

    expect(screen.getAllByText('Curls')).toHaveLength(1)
    expect(screen.queryByText('Unknown')).not.toBeInTheDocument()
    expect(screen.getAllByRole('row')).toHaveLength(5)
  })

  it('gives every block its own key when an exercise comes back', () => {
    const errors = vi.spyOn(console, 'error')
    const sets = [7, 8, 7].map(category => activitySet({ exercise_categories: [category] }))

    render(<StrengthSetsTable sets={sets} />)

    expect(screen.getAllByText(i18n.t('activityDetail.strengthSets.exercises.curls'))).toHaveLength(2)
    expect(errors).not.toHaveBeenCalled()
    errors.mockRestore()
  })

  it('formats FIT kilogram display-unit weights without changing the stored kg value', () => {
    render(<StrengthSetsTable sets={[activitySet({ weight_display_unit: 1 })]} />)

    expect(screen.getByText('100,0 kg')).toBeInTheDocument()
  })

  it('converts stored kg weights when FIT display-unit requests pounds', () => {
    render(<StrengthSetsTable sets={[activitySet({ weight_display_unit: 2 })]} />)

    expect(screen.getByText('220,5 lb')).toBeInTheDocument()
  })

  it('does not guess unknown imported display-units', () => {
    render(<StrengthSetsTable sets={[activitySet({ weight_display_unit: 0 })]} />)

    expect(screen.getByText('100,0 kg')).toBeInTheDocument()
  })

  it('uses the active UI language for imported weight number formatting', async () => {
    await i18n.changeLanguage('en')

    render(<StrengthSetsTable sets={[activitySet({ weight_display_unit: 2 })]} />)

    expect(screen.getByText('220.5 lb')).toBeInTheDocument()
  })
})
