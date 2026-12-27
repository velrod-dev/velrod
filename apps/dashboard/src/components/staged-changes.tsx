import { RocketIcon } from 'lucide-react'
import { useDeployProject, type Service } from '@/api/api.gen'
import { FormErrors } from '@/components/form-field'
import { Deploy } from '@/components/operate'
import { Button } from '@/components/ui/button'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { nameList } from '@/lib/format'
import { stagedServices } from '@/lib/services'

/**
 * Which of the project's services have changes that aren't deployed, with Deploy changes, which makes a release of
 * each, so changes across services go out together. Nothing shows while there are none.
 */
export function StagedChanges({
  projectId,
  services,
  onDeployed,
}: {
  projectId: string
  services: Service[]
  onDeployed: (message: string) => void
}) {
  const refresh = useRefreshServices(projectId)
  const deploy = useDeployProject()
  const staged = stagedServices(services)
  if (staged.length === 0) return null
  const names = nameList(staged.map((s) => s.name))
  // Those that run on a volume already, or give one up: with a first one, the new replica starts beside the old
  const stops = staged.filter((s) => s.live?.settings.mounts?.length && s.settings.mounts?.length).map((s) => s.name)
  // Why, for those nobody changed, by the reason, as many may use one that did
  const reasons = new Map<string, string[]>()
  for (const s of staged) if (s.stagedReason) reasons.set(s.stagedReason, [...(reasons.get(s.stagedReason) ?? []), s.name])
  const title =
    staged.length === 1 ? `${names} has changes that aren't deployed` : `${staged.length} services have changes that aren't deployed`

  const start = () => {
    if (deploy.isPending) return
    deploy.mutate(
      // Those listed, rather than whatever has changes by the time it arrives
      { projectId, data: { serviceIds: staged.map((s) => s.id) } },
      {
        onSuccess: () => {
          for (const s of staged) refresh(s.id)
          onDeployed(`Deploying ${names}.`)
          // The bar goes with its button once nothing's left to deploy, so focus moves to the list it was about
          document.getElementById('services-heading')?.focus()
        },
      },
    )
  }

  return (
    <section aria-labelledby="staged-heading" className="flex flex-col gap-3 rounded-lg border px-4 py-3">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h2 id="staged-heading" className="text-sm font-medium text-pretty">
            {title}
          </h2>
          {[...reasons].map(([reason, users]) => (
            <p key={reason} className="text-sm text-pretty wrap-anywhere text-muted-foreground">
              {staged.length === 1 ? reason : `${nameList(users)}: ${reason.charAt(0).toLowerCase()}${reason.slice(1)}`}
            </p>
          ))}
          <p className="text-sm text-pretty text-muted-foreground">
            {staged.length === 1 ? "Its replicas get them once they're deployed." : `${names}. Their replicas get them once they're deployed.`}
            {stops.length > 0 ? ` Deploying stops ${nameList(stops)} for a few seconds, as one replica at a time can use a volume.` : null}
          </p>
        </div>
        <Deploy>
          {/* Not disabled while it's under way, which would drop focus: a second press waits instead */}
          <Button onClick={start} aria-disabled={deploy.isPending} className="aria-disabled:opacity-50">
            <RocketIcon aria-hidden="true" />
            {deploy.isPending ? 'Deploying…' : 'Deploy changes'}
          </Button>
        </Deploy>
      </div>
      {deploy.error ? <FormErrors title="Couldn't deploy the changes" errors={[deploy.error.message]} /> : null}
    </section>
  )
}
