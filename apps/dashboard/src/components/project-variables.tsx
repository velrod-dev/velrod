import { useSuspenseQuery } from '@tanstack/react-query'
import { revealSharedVariables, setSharedVariables, type Project } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { VariableSet } from '@/components/variable-set'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { reference, shared, sharedVariablesQuery } from '@/lib/variables'

/** The project's own variables, which its services' refer to, so each value is in one place. */
export function ProjectVariables({ project }: { project: Project }) {
  const { data: variables } = useSuspenseQuery(sharedVariablesQuery(project.id))
  const refresh = useRefreshServices(project.id)
  return (
    <section aria-labelledby="shared-variables-heading" className="flex flex-col gap-3">
      <h3 id="shared-variables-heading" className="text-sm font-medium">
        Shared variables
      </h3>
      <p className="text-sm text-pretty text-muted-foreground">
        A service gets one by referring to it in its own variables, as{' '}
        <span className="font-mono text-xs wrap-anywhere">LOG_LEVEL={reference('LOG_LEVEL', shared)}</span>.
      </p>
      <VariableSet
        id="shared-variables"
        variables={variables}
        reveal={async () => successData(await revealSharedVariables(project.id)).items}
        save={async (items) => {
          const saved = successData(await setSharedVariables(project.id, { items })).items
          refresh()
          return saved
        }}
        next="Services that refer to one that changed get it once they're deployed."
        hint="One KEY=value a line, as in a .env file, which you can paste over these. A variable left out goes."
      />
    </section>
  )
}
