import { Link } from '@tanstack/react-router'
import type { DatabaseConnection, Project, Service, ServiceDatabase } from '@/api/api.gen'
import { ConnectCard, Connection, Detail, Ref } from '@/components/connect-card'
import { Button } from '@/components/ui/button'
import { downloadText } from '@/lib/logs'
import { settingsSections } from '@/lib/service-draft'
import { textLink } from '@/lib/styles'
import { connectionQuery } from '@/lib/templates'
import { reference } from '@/lib/variables'

type Props = { project: Project; service: Service; database: ServiceDatabase }

/** How to connect to a database: by a reference to its URL, or with its details. */
export function ServiceConnect(props: Props) {
  const { project, service: s, database } = props
  return (
    <ConnectCard
      project={project}
      service={s}
      summary={
        <>
          Other services use <Ref>{reference(database.urlVariable, s.hostname)}</Ref>.
        </>
      }
      given={[{ key: database.urlVariable, label: 'Variable', name: database.urlVariable, hint: 'The name the service reads it by.' }]}
      details={<Connection query={connectionQuery(s)}>{(c) => <Details {...props} connection={c} />}</Connection>}
    />
  )
}

function Details({ project, service: s, database, connection: c }: Props & { connection: DatabaseConnection }) {
  const { authority } = c
  return (
    <>
      <dl className="flex flex-col gap-3 text-sm">
        <Detail term="URL in the project" value={c.url} />
        <Detail term="User" value={c.user} />
        <Detail term="Password" value={c.password} />
        {c.name ? <Detail term="Database name" value={c.name} /> : null}
        {c.outside?.[0] ? (
          <Detail term="URL from outside, encrypted" value={c.outside[0]} hint={c.outside.length > 1 ? "Any node's address works." : undefined} />
        ) : null}
      </dl>
      {c.outside ? null : (
        <p className="text-sm text-pretty text-muted-foreground">
          To connect from outside,{' '}
          <Link
            to="/projects/$projectId"
            params={{ projectId: project.id }}
            search={(prev) => ({ ...prev, tab: 'settings' as const })}
            hash={settingsSections.network.id}
            className={textLink(true)}
          >
            open port {database.securePort} in Settings
          </Link>
          .
        </p>
      )}
      {authority ? (
        <div className="flex flex-col items-start gap-2">
          <p className="text-sm text-pretty text-muted-foreground">To check that you reached {s.name} and nothing else, have your client trust this certificate.</p>
          <Button type="button" size="sm" variant="outline" onClick={() => downloadText(`${project.name}-authority.pem`, authority)}>
            Download certificate
          </Button>
        </div>
      ) : null}
    </>
  )
}
