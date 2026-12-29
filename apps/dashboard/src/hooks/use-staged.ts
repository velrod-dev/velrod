import { createContext, use } from 'react'
import type { Service, StagedChange } from '@/api/api.gen'

// What to discard: one change of a service, all of a service's, or with neither, all of the project's
export type Discarding = { service?: Service; change?: StagedChange }

type Staged = {
  // The services with something to deploy
  services: Service[]
  // Opens the list of every change
  review: () => void
  // Asks before discarding
  discard: (what: Discarding) => void
  // Deploys them all together
  deploy: { start: () => void; pending: boolean; error?: string }
}

/** StagedChangesProvider gives it. */
export const StagedContext = createContext<Staged | null>(null)

/** The project's changes that aren't deployed, for whatever shows them to review, discard or deploy. */
export const useStaged = () => use(StagedContext)!
