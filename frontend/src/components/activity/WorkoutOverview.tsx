import { useTranslation } from 'react-i18next'
import type { Workout, WorkoutStep } from '@/api/types'
import { exerciseCategoryLabel } from '@/lib/exerciseCategories'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatStepDuration, intensityLabel, stepDuration, workoutIntensity } from '@/lib/workoutSteps'

interface Props {
  workout: Workout
}

/** Width of a bar: its time in seconds, and the same share for every step without a known time. */
function stepWeight(step: WorkoutStep): number {
  const duration = stepDuration(step)
  return (duration.kind === 'time' ? duration.seconds : null) ?? 30
}

export function WorkoutOverview({ workout }: Props) {
  const { t } = useTranslation()
  const { options: unitOptions } = useUnitFormatters()
  if (!workout.steps?.length) return null

  const renderSteps = workout.steps.filter(s => stepDuration(s).kind !== 'repeat')
  if (renderSteps.length === 0) return null
  // Every step may last zero seconds; the bars then have their smallest width.
  const totalWeight = renderSteps.reduce((acc, s) => acc + stepWeight(s), 0) || 1

  const repeatTargets = new Set(
    workout.steps.flatMap(s => {
      const duration = stepDuration(s)
      return duration.kind === 'repeat' && duration.fromStep != null ? [duration.fromStep] : []
    }),
  )

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="px-4 py-3 bg-neutral-50 dark:bg-neutral-900/60 border-b border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('activityDetail.workout.title')}
          {workout.name ? `: ${workout.name}` : ''}
        </h3>
      </div>
      <div className="px-4 py-3">
        <div className="flex h-20 gap-0.5 rounded-lg overflow-x-auto">
          {renderSteps.map((step, i) => {
            const pct = (stepWeight(step) / totalWeight) * 100
            const color = workoutIntensity(step.intensity).barClass
            const label =
              step.step_name ||
              exerciseCategoryLabel(step.exercise_category, t) ||
              intensityLabel(step.intensity, t) ||
              ''
            const dur = formatStepDuration(step, t, unitOptions) ?? ''
            const isLoopStart = repeatTargets.has(step.message_index)

            return (
              <div
                key={i}
                className={`${color} flex flex-col items-center justify-center text-white text-[10px] leading-tight overflow-hidden relative`}
                style={{ width: `${pct}%`, minWidth: '4px' }}
                title={[label, dur].filter(Boolean).join(' — ')}
              >
                {pct > 8 && <span className="font-medium truncate px-1">{label}</span>}
                {pct > 12 && dur && <span className="opacity-80">{dur}</span>}
                {isLoopStart && (
                  <div
                    className="absolute -bottom-0.5 left-0 right-0 h-1 bg-white/50 rounded-full"
                    title={t('activityDetail.workout.repeatFromHere')}
                  />
                )}
              </div>
            )
          })}
        </div>
      </div>
    </div>
  )
}
