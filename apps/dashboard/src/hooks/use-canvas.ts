import { createContext, use } from 'react'
import type { Service } from '@/api/api.gen'
import type { Action } from '@/components/service-actions'

// What every card shares: the project's services, which one is open, whether cards move, and each one's actions
type Canvas = { projectId: string; services: Service[]; open?: string; canMove: boolean; actionsFor: (s: Service) => Action[][] }

/** ServiceCanvas gives it. */
export const CanvasContext = createContext<Canvas | null>(null)

/** The canvas a card is on. */
export const useCanvas = () => use(CanvasContext)!
