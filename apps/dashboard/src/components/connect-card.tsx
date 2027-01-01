import { useQuery, type QueryKey, type UseQueryOptions } from '@tanstack/react-query'
import { useId, useState, type ReactNode } from 'react'
import type { Project, Service } from '@/api/api.gen'
import { Announcement } from '@/components/announcement'
import { CopyButton } from '@/components/copy-button'
import { FormErrors } from '@/components/form-field'
import { Notice } from '@/components/notice'
import { Button } from '@/components/ui/button'
import { UseInService, type Given } from '@/components/use-in-service'
import { useAllowed } from '@/hooks/use-allowed'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { nameList } from '@/lib/format'
import { servicesQuery } from '@/lib/services'
import { templated } from '@/lib/templates'

/**
 * How to connect to a service Velrod knows the ways into: from the project's services, by references to its variables, or
 * with its details, its password or key among them, which are read once they're asked for and forgotten once they're hidden.
 */
export function ConnectCard({
  project,
  service: s,
  summary,
  given,
  details,
  more,
}: {
  project: Project
  service: Service
  summary: ReactNode
  given: Given[]
  details: ReactNode
  // What else there is to see to, given what to call with what was done once it's gone for it
  more?: (onDone: (message: string) => void) => ReactNode
}) {
  const canDeploy = useAllowed('deploy') && !s.deleting && !project.deleting
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const [shown, setShown] = useState(false)
  const { data: services = [] } = useQuery(servicesQuery(project.id))
  const others = services.filter((o) => o.id !== s.id && !o.deleting && !templated(o))
  const id = useId()
  return (
    <section aria-labelledby={`${id}-heading`} className="flex flex-col gap-3 rounded-lg border p-4">
      <div className="flex flex-col gap-1">
        <h3 id={`${id}-heading`} tabIndex={-1} className="text-sm font-medium outline-none">
          Connect
        </h3>
        <p className="text-sm text-pretty text-muted-foreground">{summary}</p>
      </div>
      <Notice message={notice} />
      {canDeploy ? (
        <div className="flex flex-wrap gap-2">
          {others.length > 0 ? (
            <UseInService
              service={s}
              given={given}
              others={others}
              onDone={({ service, names }) => {
                refresh(service.id)
                setNotice(`${service.name} gets ${nameList(names)} once you deploy the changes.`)
              }}
            />
          ) : null}
          <Button type="button" size="sm" variant="outline" onClick={() => setShown((v) => !v)}>
            {shown ? 'Hide details' : 'Show details'}
          </Button>
        </div>
      ) : null}
      {shown ? details : null}
      {more?.((message) => {
        setNotice(message)
        document.getElementById(`${id}-heading`)?.focus()
      })}
    </section>
  )
}

/** What the query reads, once it has, with how that goes meanwhile. */
export function Connection<T, K extends QueryKey>({ query, children }: { query: UseQueryOptions<T, Error, T, K>; children: (connection: T) => ReactNode }) {
  const connection = useQuery(query)
  return (
    <>
      <Announcement message={connection.data ? 'Showing how to connect.' : connection.isError ? '' : 'Reading how to connect.'} />
      {connection.data ? (
        <div className="flex flex-col gap-4">{children(connection.data)}</div>
      ) : connection.isError ? (
        <FormErrors title="Couldn't read how to connect" errors={[connection.error.message]} />
      ) : (
        <p className="text-sm text-muted-foreground">Reading…</p>
      )}
    </>
  )
}

/** One of its details, to copy, in a list of them. */
export function Detail({ term, value, hint }: { term: string; value: string; hint?: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground">{term}</dt>
      <dd className="flex min-w-0 items-start gap-2">
        <span className="min-w-0 self-center font-mono text-xs wrap-anywhere">{value}</span>
        <CopyButton text={value} label={`Copy ${term.replace(/^[A-Z](?=[a-z])/, (c) => c.toLowerCase())}`} className="shrink-0" />
      </dd>
      {hint ? <dd className="text-muted-foreground">{hint}</dd> : null}
    </div>
  )
}

/** What others refer to, as their variables have it. */
export const Ref = ({ children }: { children: ReactNode }) => <span className="font-mono text-xs wrap-anywhere text-foreground">{children}</span>
