import { useState } from 'react'

/**
 * Which step's row takes focus as the person starts a run of it, when the button they used goes away. It counts the
 * starts, so each moves focus, whether or not the last was of the same step.
 */
export function useStarted<Step extends string>() {
  const [last, setLast] = useState<{ step: Step; count: number }>()
  return {
    start: (step: Step) => setLast((l) => ({ step, count: (l?.count ?? 0) + 1 })),
    // For the row's focus: 0 leaves it alone, and any other number that's new moves it there
    focus: (step: Step) => (last?.step === step ? last.count : 0),
  }
}

export type Started<Step extends string> = ReturnType<typeof useStarted<Step>>
