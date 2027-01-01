import type { TFunction } from 'i18next'

// FIT `exercise_category`. The profile leaves 48 and 51 undefined.
const EXERCISE_LABEL_KEYS: Record<number, string> = {
  0: 'benchPress',
  1: 'calfRaise',
  2: 'cardio',
  3: 'carry',
  4: 'chop',
  5: 'core',
  6: 'crunches',
  7: 'curls',
  8: 'deadlift',
  9: 'flye',
  10: 'hipRaise',
  11: 'hipStability',
  12: 'hipSwing',
  13: 'hyperextension',
  14: 'lateralRaise',
  15: 'legCurl',
  16: 'legRaise',
  17: 'lunge',
  18: 'olympicLift',
  19: 'plank',
  20: 'plyometrics',
  21: 'pullUp',
  22: 'pushUp',
  23: 'rowExercise',
  24: 'shoulderPress',
  25: 'shoulderStability',
  26: 'shrug',
  27: 'sitUps',
  28: 'squat',
  29: 'totalBody',
  30: 'tricepsExtension',
  31: 'warmUp',
  32: 'run',
  33: 'bike',
  34: 'cardioSensors',
  35: 'move',
  36: 'pose',
  37: 'bandedExercises',
  38: 'battleRope',
  39: 'elliptical',
  40: 'floorClimb',
  41: 'indoorBike',
  42: 'indoorRow',
  43: 'ladder',
  44: 'sandbag',
  45: 'sled',
  46: 'sledgeHammer',
  47: 'stairStepper',
  49: 'suspension',
  50: 'tire',
  52: 'runIndoor',
  53: 'bikeOutdoor',
}

/**
 * The name of an exercise category, the number for one the profile does not define. Undefined without a category:
 * a missing one and the FIT value for "unknown" are stored as negative numbers or not at all.
 */
export function exerciseCategoryLabel(category: number | undefined, t: TFunction): string | undefined {
  if (category == null || category < 0) return undefined
  const key = EXERCISE_LABEL_KEYS[category]
  return key
    ? t(`activityDetail.strengthSets.exercises.${key}`)
    : t('activityDetail.strengthSets.exerciseNumber', { number: category })
}
