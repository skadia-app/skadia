const transferIssues = {
  bikeHandlebar: ['stay', 'transfer', 'transferLeft', 'transferRight', 'store'],
  bikeDirect: ['stay', 'transfer', 'transferLeft', 'transferRight', 'store'],
  bikeCrankMeter: ['stay', 'transfer', 'store'],
  bikeCrankArm: ['stay', 'transfer', 'store'],
} as const

export function isBikeTransfer(code: string) {
  return Object.hasOwn(transferIssues, code)
}

const bikeIssues = {
  ...transferIssues,
  bikeCrankRetire: ['stay'],
  bikeCrankGroup: [],
  bikeUnclear: ['left', 'right', 'pairLeft', 'pairRight', 'store', 'storeOther'],
  bikeSideMismatch: ['correct'],
  bikeConflict: ['store', 'storeOther'],
  bikePlace: [],
  bikePair: [],
} as const satisfies Record<string, readonly string[]>

export function bikeIssueCode(code: string): keyof typeof bikeIssues | undefined {
  return Object.hasOwn(bikeIssues, code) ? (code as keyof typeof bikeIssues) : undefined
}

export const bikeChoiceIssues = Object.keys(bikeIssues).filter(
  code => bikeIssues[code as keyof typeof bikeIssues].length,
)

/** A local slot is part of the decision, but never part of a translation key. */
export function bikeAnswer(choice: string) {
  const match = /^(transfer(?:Left|Right)?):(.+)$/.exec(choice)
  return match ? { action: match[1], slot: match[2] } : { action: choice }
}

/** When the server offers a subset, keep only those answers and put the default first. */
export function bikeIssueChoices(code: keyof typeof bikeIssues, choices?: readonly string[]) {
  return bikeIssues[code].flatMap(action => choices?.filter(choice => bikeAnswer(choice).action === action) ?? [])
}
