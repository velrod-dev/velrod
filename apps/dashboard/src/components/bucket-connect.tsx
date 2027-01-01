import { useQuery } from '@tanstack/react-query'
import { KeyRoundIcon } from 'lucide-react'
import { useId, useState } from 'react'
import { useRevokeOldBucketKeys, useRotateBucketKey, type Project, type Service, type ServiceBucket } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { ConnectCard, Connection, Detail, Ref } from '@/components/connect-card'
import { CopyButton } from '@/components/copy-button'
import { SettingsSection } from '@/components/settings-section'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import type { Given } from '@/components/use-in-service'
import { useAllowed } from '@/hooks/use-allowed'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { bucketConnectionQuery, clients, keySection } from '@/lib/buckets'
import { plural } from '@/lib/clusters'
import { nameList } from '@/lib/format'
import { servicesQuery } from '@/lib/services'
import { reference } from '@/lib/variables'

// By the names S3 clients read on their own, but for the bucket's
const given: Given[] = [
  { key: 'BUCKET', label: 'Bucket', name: 'S3_BUCKET' },
  { key: 'ENDPOINT', label: 'Endpoint', name: 'AWS_ENDPOINT_URL' },
  { key: 'REGION', label: 'Region', name: 'AWS_REGION' },
  { key: 'ACCESS_KEY_ID', label: 'Access key ID', name: 'AWS_ACCESS_KEY_ID' },
  { key: 'SECRET_ACCESS_KEY', label: 'Secret access key', name: 'AWS_SECRET_ACCESS_KEY' },
]
const publicly: Given = { key: 'PUBLIC_ENDPOINT', label: 'Public endpoint', name: 'S3_PUBLIC_ENDPOINT', hint: 'For signing links that browsers open.' }

type Props = { project: Project; service: Service; bucket: ServiceBucket }

/** How to connect to a bucket: by references to its variables, or with its details; and its old keys, while it takes any. */
export function BucketConnect({ project, service: s, bucket }: Props) {
  return (
    <ConnectCard
      project={project}
      service={s}
      summary={
        <>
          Other services use <Ref>{reference('ENDPOINT', s.hostname)}</Ref> and the rest of its variables, over the S3 API.
        </>
      }
      given={s.domains.length > 0 ? [...given, publicly] : given}
      details={
        <Connection query={bucketConnectionQuery(s)}>
          {(c) => (
            <>
              <dl className="flex flex-col gap-3 text-sm">
                <Detail term="Bucket" value={c.bucket} />
                <Detail term="Endpoint in the project" value={c.endpoint} />
                {c.publicEndpoint ? <Detail term="Public endpoint" value={c.publicEndpoint} /> : null}
                <Detail term="Region" value={c.region} />
                <Detail term="Access key ID" value={c.accessKeyId} />
                <Detail term="Secret access key" value={c.secretAccessKey} />
              </dl>
              <ClientCode />
            </>
          )}
        </Connection>
      }
      more={(onDone) => (bucket.oldKeys > 0 ? <OldKeys project={project} service={s} bucket={bucket} onRevoked={onDone} /> : null)}
    />
  )
}

// How to make a client in the language picked
function ClientCode() {
  const [language, setLanguage] = useState(clients[0].language)
  const { code } = clients.find((c) => c.language === language)!
  const id = useId()
  return (
    <figure aria-labelledby={`${id}-caption`} className="overflow-hidden rounded-lg border">
      <figcaption className="flex flex-wrap items-center gap-2 border-b bg-muted py-1.5 ps-3 pe-1.5">
        <span id={`${id}-caption`} className="me-auto text-sm">
          Client setup
        </span>
        <NativeSelect aria-label="Language" size="sm" value={language} onChange={(e) => setLanguage(e.currentTarget.value)}>
          {clients.map((c) => (
            <NativeSelectOption key={c.language}>{c.language}</NativeSelectOption>
          ))}
        </NativeSelect>
        <CopyButton text={code} label="Copy the code" />
      </figcaption>
      <pre className="bg-terminal px-3 py-2.5 font-mono text-xs leading-5 whitespace-pre-wrap text-terminal-foreground wrap-anywhere">
        <code>{code}</code>
      </pre>
    </figure>
  )
}

// The keys from before its current one, which work until they're revoked, and what would stop working then
function OldKeys({ project, service: s, bucket, onRevoked }: Props & { onRevoked: (message: string) => void }) {
  const canDeploy = useAllowed('deploy') && !s.deleting && !project.deleting
  const refresh = useRefreshServices(project.id)
  const revoke = useRevokeOldBucketKeys()
  const { data: services = [] } = useQuery(servicesQuery(project.id))
  const users = services.filter((o) => bucket.oldKeyUsers.includes(o.id)).map((o) => o.name)
  const keys = plural(bucket.oldKeys, 'old key', 'old keys')
  const still = users.length > 0 ? `${nameList(users)} still ${users.length === 1 ? 'uses' : 'use'} ${bucket.oldKeys === 1 ? 'it' : 'one'}, so deploy ${users.length === 1 ? 'it' : 'them'} first.` : ''
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-t pt-3">
      <p className="flex min-w-0 flex-1 basis-56 items-start gap-2 text-sm text-pretty">
        <KeyRoundIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 wrap-anywhere">
          {keys} still {bucket.oldKeys === 1 ? 'works' : 'work'}. {still}
        </span>
      </p>
      {canDeploy ? (
        <ConfirmDialog
          label={bucket.oldKeys === 1 ? 'Revoke old key…' : 'Revoke old keys…'}
          title={`Revoke ${s.name}'s ${bucket.oldKeys === 1 ? 'old key' : 'old keys'}?`}
          intro={`${still ? `${still} ` : ''}Whatever uses ${bucket.oldKeys === 1 ? 'it' : 'them'} loses access, and so does a service rolled back to before the new key. It can't be undone.`}
          confirm={`Revoke ${keys}`}
          pendingLabel="Revoking…"
          destructive
          errorTitle="Velrod couldn't revoke them all."
          onConfirm={() => revoke.mutateAsync({ serviceId: s.id })}
          onDone={() => {
            refresh(s.id)
            onRevoked(`Revoked ${s.name}'s old keys.`)
          }}
        />
      ) : null}
    </div>
  )
}

/** The bucket's key, as its settings have it: a new one is staged, and the current one works until it's revoked. */
export function BucketKey({ service: s, onSaved }: { service: Service; onSaved: (message: string) => void }) {
  const rotate = useRotateBucketKey()
  const refresh = useRefreshServices(s.projectId)
  return (
    <SettingsSection {...keySection} hint="What services sign in to the bucket with.">
      <div>
        <ConfirmDialog
          label="Rotate key…"
          title={`Rotate ${s.name}'s key?`}
          intro="The bucket and the services that refer to its key get a new one with the next deploy. The old key works until you revoke it."
          confirm="Rotate key"
          pendingLabel="Rotating…"
          errorTitle="The key is as it was."
          onConfirm={async () => successData(await rotate.mutateAsync({ serviceId: s.id }))}
          onDone={() => {
            refresh(s.id)
            onSaved('New key staged. Deploy to apply it.')
          }}
        />
      </div>
    </SettingsSection>
  )
}
