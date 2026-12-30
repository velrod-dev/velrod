import { useSuspenseQuery } from '@tanstack/react-query'
import { TriangleAlertIcon } from 'lucide-react'
import { revealVariables, setVariables, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { VariableSet } from '@/components/variable-set'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { nameList } from '@/lib/format'
import { variablesQuery } from '@/lib/variables'

/** The service's variables. Saving them stages them, for its replicas to get once they're deployed. */
export function ServiceVariables({ service }: { service: Service }) {
  const { data: variables } = useSuspenseQuery(variablesQuery(service.id))
  const refresh = useRefreshServices(service.projectId)
  const fixed = service.database?.fixedVariables ?? []
  return (
    <div className="flex flex-col gap-4 px-4 py-4">
      <VariablesProblem service={service} />
      {fixed.length > 0 ? (
        <p className="text-sm text-pretty wrap-anywhere text-muted-foreground">{nameList(fixed)} can't change after the first deploy.</p>
      ) : null}
      <VariableSet
        variables={variables}
        // Discarding a value changes neither its name nor what it refers to
        version={JSON.stringify(service.changes.filter((c) => c.what === 'variable'))}
        reveal={async () => successData(await revealVariables(service.id)).items}
        save={async (items) => {
          const saved = successData(await setVariables(service.id, { items })).items
          refresh(service.id)
          return saved
        }}
        done="Saved and staged. Deploy to apply it."
        refers={{ projectId: service.projectId, service }}
      />
    </div>
  )
}

/** Why the service can't deploy, when what its variables refer to isn't there any more. */
export function VariablesProblem({ service }: { service: Service }) {
  if (!service.variablesProblem) return null
  return (
    <p className="flex items-start gap-1.5 text-sm text-pretty">
      <TriangleAlertIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-warning" />
      <span className="min-w-0 wrap-anywhere">{service.variablesProblem} Until that's changed, it can't deploy.</span>
    </p>
  )
}
