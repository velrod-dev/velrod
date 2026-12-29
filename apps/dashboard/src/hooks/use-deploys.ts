import { useNavigate } from '@tanstack/react-router'
import { useCancelRelease, useCreateRelease, type Release, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import type { ProjectSearch } from '@/lib/services'

type Reports = {
  // Says what's under way, once it is
  onDone: (message: string) => void
  // Says why it isn't, for a caller that doesn't show error itself
  onError?: (message: string) => void
}

/** Makes a release of a service, of its draft or of an earlier release, and shows its releases, with the new one on its way. */
export function useDeployRelease(projectId: string, { onDone, onError }: Reports) {
  const navigate = useNavigate()
  const refresh = useRefreshServices(projectId)
  const create = useCreateRelease()
  const deploy = async (service: Service, again?: Release) => {
    const release = successData(await create.mutateAsync({ serviceId: service.id, data: { redeployOf: again?.id } }))
    refresh(service.id)
    onDone(`Deploying v${release.number} of ${service.name}${again ? `, with v${again.number}'s settings and image` : ''}.`)
    void navigate({
      to: '/projects/$projectId',
      params: { projectId },
      search: (prev: ProjectSearch) => ({ ...prev, add: undefined, service: service.id, tab: 'releases' as const, release: undefined }),
    })
  }
  return {
    pending: create.isPending,
    error: create.error?.message,
    // For a dialog, which waits for it and says why it failed
    deploy,
    start: (service: Service, again?: Release) => {
      if (create.isPending || service.deleting) return
      deploy(service, again).catch((e: Error) => onError?.(`Couldn't deploy ${service.name}: ${e.message}`))
    },
  }
}

/** Cancels a release on its way: one queued never runs, and one deploying stops at its next step. */
export function useCancelDeploy(projectId: string, { onDone, onError }: Reports) {
  const refresh = useRefreshServices(projectId)
  const cancel = useCancelRelease()
  return {
    pending: cancel.isPending,
    error: cancel.error?.message,
    start: (service: Service, release: Release) => {
      if (cancel.isPending) return
      cancel.mutate(
        { releaseId: release.id },
        {
          onSuccess: () => {
            refresh(service.id)
            onDone(
              release.status === 'queued'
                ? `Cancelled v${release.number} of ${service.name}.`
                : `Cancelling v${release.number} of ${service.name}: it stops at its next step and goes back to what ran before.`,
            )
          },
          onError: (e) => onError?.(`Couldn't cancel v${release.number} of ${service.name}: ${e.message}`),
        },
      )
    },
  }
}
