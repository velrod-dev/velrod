import { useSuspenseQuery } from '@tanstack/react-query'
import { TriangleAlertIcon } from 'lucide-react'
import { revealVariables, setVariables, type Service } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { VariableSet } from '@/components/variable-set'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { reference, variablesQuery } from '@/lib/variables'

/** The service's variables. Saving them changes the draft, which its replicas get once it's deployed. */
export function ServiceVariables({ service }: { service: Service }) {
  const { data: variables } = useSuspenseQuery(variablesQuery(service.id))
  const refresh = useRefreshServices(service.projectId)
  return (
    <div className="flex flex-col gap-4 px-4 py-4">
      <VariablesProblem service={service} />
      <VariableSet
        id="service-variables"
        variables={variables}
        reveal={async () => successData(await revealVariables(service.id)).items}
        save={async (items) => {
          const saved = successData(await setVariables(service.id, { items })).items
          refresh(service.id)
          return saved
        }}
        next="They reach its replicas once it's deployed."
        hint={
          <>
            One KEY=value a line, as in a .env file, which you can paste over these. A variable left out goes. A value can use
            another service's variable, as <span className="font-mono text-xs wrap-anywhere">{reference('DATABASE_URL', 'postgres')}</span>.
          </>
        }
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
