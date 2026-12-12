import { useRouteContext } from '@tanstack/react-router'
import type { Permission } from '@/api/api.gen'

// Whether the signed-in person's role gives permission, so a page shows only the actions they can take. The server
// refuses the rest all the same.
export function useAllowed(permission: Permission) {
  return useRouteContext({ from: '/_signed-in', select: (context) => context.permissions.includes(permission) })
}
