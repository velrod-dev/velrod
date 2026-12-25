import { useQueryClient } from '@tanstack/react-query'
import { ClockIcon } from 'lucide-react'
import { Fragment, useEffect, useRef, type ReactNode } from 'react'
import { useRenewCertificates, type Cluster, type ClusterCertificates, type SetupRun } from '@/api/api.gen'
import { ApiError, successData } from '@/api/fetch'
import { Announcement } from '@/components/announcement'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { DataTable, DataTableBody, DataTableCell, DataTableHeader, DataTableRow, DataTableRowHeader } from '@/components/data-table'
import { Operate } from '@/components/operate'
import { RequestedBy } from '@/components/requested-by'
import { StageTable } from '@/components/setup-status'
import { ToneIcon } from '@/components/state-badge'
import { StatusRow } from '@/components/status-row'
import { TableHead, TableRow } from '@/components/ui/table'
import { When } from '@/components/when'
import { useAllowed } from '@/hooks/use-allowed'
import { displayStatus, type RunStatus } from '@/hooks/use-run-log'
import { certificateGroups, certificatesQuery, type CertificateGroup, type Renewer } from '@/lib/cluster-certificates'
import { dayFormat, daysAway, duration, finishedFormat, isPast, nameList } from '@/lib/format'
import { expiryTone, noError } from '@/lib/states'
import { textLink } from '@/lib/styles'

const waiting = <ClockIcon aria-hidden="true" className="size-4 text-muted-foreground" />

/**
 * The Kubernetes certificates row: until when those of the cluster's control plane last, as Velrod last read them, and
 * the run that renews them, which starts once a dialog that says what it does is confirmed.
 */
export function KubernetesCertificates({
  cluster,
  certificates,
  logStatus,
  idle,
  focus,
  onStarted,
  open,
  onOpenChange,
}: {
  cluster: Cluster
  certificates: ClusterCertificates
  // The status the latest run's log reports
  logStatus: RunStatus | undefined
  // Nothing else of the cluster's waits or runs, so a run could start
  idle: boolean
  // Moves focus to the row each time it changes, as useStarted counts
  focus: number
  onStarted: () => void
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const { run, readAt, problem } = certificates
  const status = run ? displayStatus(run.status, logStatus) : undefined
  const groups = certificateGroups(certificates)
  const summaryRef = useRef<HTMLElement>(null)
  const operate = useAllowed('operate')
  useEffect(() => {
    if (focus) summaryRef.current?.focus()
  }, [focus])
  const { icon, title, text } = rowState(certificates, groups, status, operate)
  const finished = run && (status === 'done' || status === 'failed') && run.startedAt && run.finishedAt ? { from: run.startedAt, to: run.finishedAt } : null
  // Before Velrod has read them, it can't tell that it can't renew any
  const renewable = groups.length === 0 || groups.some((g) => g.renewer === 'velrod')

  return (
    <>
      <StatusRow
        label="Kubernetes certificates"
        icon={icon}
        title={title}
        open={open}
        onOpenChange={onOpenChange}
        summaryRef={summaryRef}
        actions={idle && renewable ? <Renew cluster={cluster} groups={groups} again={status === 'failed'} onStarted={onStarted} /> : null}
      >
        <div className="flex flex-col gap-3 text-sm">
          <div className="flex flex-col gap-0.5 text-muted-foreground">
            <p>{text}</p>
            {problem && readAt ? <p>Velrod couldn't read them again: {problem}</p> : null}
            {readAt ? (
              <p>
                Read <When time={readAt} />.
              </p>
            ) : null}
            {finished ? (
              <p>
                {status === 'done' ? 'Renewed ' : 'Stopped '}
                <time dateTime={finished.to}>{finishedFormat.format(new Date(finished.to))}</time>, in {duration(finished.from, finished.to)}.
              </p>
            ) : null}
            <RequestedBy run={run} />
          </div>
          {run ? <StageTable run={run} nodes={cluster.nodes} undoing={false} linkNodes caption="The control plane's stages" /> : null}
          {groups.length > 0 ? <Expiries groups={groups} /> : null}
        </div>
      </StatusRow>
      {run && status ? <Announcement message={runMessage(run, status, title)} /> : null}
    </>
  )
}

// What a screen reader hears as a run moves on, in the row's own words
function runMessage(run: SetupRun, status: RunStatus, title: string) {
  if (status === 'queued') return "Waiting for Velrod's worker to renew the certificates."
  if (status === 'running') return `${title}.`
  if (status === 'failed') return `${title}. ${run.error ?? ''}`
  return `Finished: the certificates are renewed. ${title}.`
}

// Where the row is: a run, then when the first certificate expires
function rowState(
  { run, problem }: ClusterCertificates,
  groups: CertificateGroup[],
  status: RunStatus | undefined,
  // Whether the reader may renew them, so the text names the button only to those who have it
  operate: boolean,
): { icon: ReactNode; title: string; text: ReactNode } {
  if (status === 'queued') {
    return { icon: waiting, title: 'Waiting for the worker', text: "It starts once Velrod's worker picks it up. If it doesn't, make sure velrod worker is running." }
  }
  if (status === 'running') {
    return {
      icon: <ToneIcon tone="busy" />,
      title: 'Renewing',
      text: 'Velrod renews them on the control plane, then restarts it to use them. The API server stops answering for some seconds, and the workloads keep running.',
    }
  }
  if (run && status === 'failed') {
    const renewed = run.nodes.some((n) => n.stages.some((s) => s.stage === 'renewal' && s.status === 'done'))
    return {
      icon: <ToneIcon tone="bad" />,
      title: renewed ? "Renewed, but the control plane isn't back" : "The certificates aren't renewed",
      text: `${run.error ?? noError} The table says why. ${operate ? 'Fix that, then try again.' : 'An operator or admin can fix that, then try again.'}`,
    }
  }
  const first = groups.at(0)
  if (!first) {
    return problem
      ? { icon: <ToneIcon tone="bad" />, title: "Couldn't read them", text: `${problem} Velrod tries again every few minutes.` }
      : { icon: waiting, title: 'Not read yet', text: 'Velrod reads them from the control plane shortly, then every hour.' }
  }
  const tone = expiryTone(first.expiresAt)
  const on = dayFormat.format(new Date(first.expiresAt))
  if (tone === 'ok') {
    const renewing = operate ? ' Every upgrade renews them, and you can renew them at any time.' : ' Every upgrade renews them.'
    return {
      icon: <ToneIcon tone="ok" />,
      title: `Valid until ${on}`,
      text: `The control plane's components prove who they are with them, and once one expires, nothing reaches the API server.${groups.some((g) => g.renewer === 'velrod') ? renewing : ''}`,
    }
  }
  const past = isPast(first.expiresAt)
  const consequence = past
    ? `Nothing has reached the API server since ${on}, so kubectl, deploys and Velrod's readings fail. Workloads that were running keep running.`
    : `Once the first expires, on ${on}, nothing reaches the API server: kubectl, deploys and Velrod's readings fail.`
  // Those Velrod renews may need it too, when the first to expire is one it can't
  const others = first.renewer !== 'velrod' && groups.some((g) => g.renewer === 'velrod' && expiryTone(g.expiresAt) !== 'ok')
  return {
    icon: <ToneIcon tone={tone} />,
    title: past ? `Expired on ${on}` : `Expiring ${daysAway(first.expiresAt)}`,
    text: (
      <>
        {consequence} {remedy(first, past, operate)}
        {others ? ' Velrod can renew the others that need it.' : null}
      </>
    ),
  }
}

// What to do about the certificates that expire first. Once they have, an upgrade can't, as it needs the API server
function remedy({ renewer, names }: CertificateGroup, past: boolean, operate: boolean): ReactNode {
  switch (renewer) {
    case 'velrod':
      if (!operate) return 'An operator or admin can renew them.'
      return past ? 'Renew them now.' : 'Renew them now, or upgrade the cluster, which renews them too.'
    case 'elsewhere':
      return `The key that signs ${nameList(names)} isn't on the control plane, so renew ${names.length === 1 ? 'it' : 'them'} where that's kept.`
    case 'by-hand':
      return (
        <>
          kubeadm doesn't renew authorities, which sign the other certificates. Replace {nameList(names)} by hand, as{' '}
          <a href="https://kubernetes.io/docs/tasks/tls/manual-rotation-of-ca-certificates/" target="_blank" rel="noreferrer" className={textLink(true)}>
            Kubernetes' guide to rotating them
            <span className="sr-only"> (opens in a new tab)</span>
          </a>{' '}
          says.
        </>
      )
  }
}

const renewedBy: Record<Renewer, string> = {
  velrod: 'Velrod, or an upgrade',
  elsewhere: 'You, where the signing key is kept',
  'by-hand': 'You, by hand: they sign the others',
}

// Each certificate by kubeadm's name for it, those alike in one row
function Expiries({ groups }: { groups: CertificateGroup[] }) {
  return (
    <DataTable caption="When each certificate expires, and who renews it" className="max-h-none">
      <DataTableHeader>
        <TableRow>
          <TableHead scope="col" className="px-4">
            Certificates
          </TableHead>
          <TableHead scope="col">Expires</TableHead>
          <TableHead scope="col">Renewed by</TableHead>
        </TableRow>
      </DataTableHeader>
      <DataTableBody>
        {groups.map((g) => {
          const tone = expiryTone(g.expiresAt)
          return (
            <DataTableRow key={`${g.expiresAt}/${g.renewer}`}>
              <DataTableRowHeader className="h-auto py-2 font-mono text-[0.8125rem] font-normal whitespace-normal">
                {g.names.map((name, i) => (
                  // Whole, as one broken at its hyphen reads as two
                  <Fragment key={name}>
                    <span className="whitespace-nowrap">{i < g.names.length - 1 ? `${name},` : name}</span>{' '}
                  </Fragment>
                ))}
              </DataTableRowHeader>
              <DataTableCell label="Expires">
                <span className="inline-flex items-center gap-1.5">
                  {tone === 'ok' ? null : <ToneIcon tone={tone} />}
                  <span>
                    <time dateTime={g.expiresAt}>{dayFormat.format(new Date(g.expiresAt))}</time>
                    {tone === 'ok' ? null : `, ${daysAway(g.expiresAt)}`}
                  </span>
                </span>
              </DataTableCell>
              <DataTableCell label="Renewed by" className="@max-3xl:whitespace-normal">
                {renewedBy[g.renewer]}
              </DataTableCell>
            </DataTableRow>
          )
        })}
      </DataTableBody>
    </DataTable>
  )
}

// The button that renews the certificates, and the dialog that says what that does first
function Renew({ cluster, groups, again, onStarted }: { cluster: Cluster; groups: CertificateGroup[]; again: boolean; onStarted: () => void }) {
  const queryClient = useQueryClient()
  const { mutateAsync } = useRenewCertificates()
  const { queryKey } = certificatesQuery(cluster.id)
  const controlPlane = cluster.nodes.find((n) => n.role === 'control-plane')
  const mine = groups.find((g) => g.renewer === 'velrod')
  const elsewhere = groups.filter((g) => g.renewer === 'elsewhere').flatMap((g) => g.names)
  const pressing = mine && expiryTone(mine.expiresAt) !== 'ok'
  const expired = mine && isPast(mine.expiresAt)

  return (
    <Operate>
      <ConfirmDialog
        label={
          <>
            {again ? 'Try again' : 'Renew'}
            <span className="sr-only">{again ? ' to renew the certificates' : ' the certificates'}</span>
          </>
        }
        variant={pressing ? 'default' : 'outline'}
        title={`Renew ${cluster.name}'s certificates?`}
        intro={
          expired
            ? "Its API server answers again once they're renewed, which takes a minute or two. The workloads keep running."
            : 'Its API server stops answering for about 10 seconds, so kubectl fails and deploys wait. The workloads keep running.'
        }
        confirm="Renew certificates"
        errorTitle="The renewal didn't start."
        onConfirm={() =>
          mutateAsync({ clusterId: cluster.id }, {
            // What runs on the cluster moved on since the page read it
            onError: (err) => void (err instanceof ApiError && err.status === 409 && queryClient.invalidateQueries({ queryKey })),
          })
        }
        onDone={(res) => {
          onStarted()
          queryClient.setQueryData(queryKey, successData(res))
        }}
      >
        <section className="flex flex-col gap-1">
          <h2 className="font-medium">What it does</h2>
          <ul className="flex list-disc flex-col gap-1 ps-5">
            <li>Renews the certificates kubeadm made on {controlPlane?.name ?? 'the control plane'}, for a year unless its config says otherwise.</li>
            {elsewhere.length > 0 ? <li>Leaves {nameList(elsewhere)}, as the key that signs {elsewhere.length === 1 ? 'it' : 'them'} is kept elsewhere.</li> : null}
            <li>Restarts etcd, the API server, the controller manager and the scheduler, which read them as they start.</li>
            {cluster.kubectlForSshUser && controlPlane && controlPlane.sshUser !== 'root' ? (
              <li>Gives {controlPlane.sshUser} the renewed admin kubeconfig, unless they've changed theirs.</li>
            ) : null}
          </ul>
        </section>
        <p className="text-muted-foreground">
          Copies of the admin kubeconfig, admin.conf, that you made yourself{' '}
          {expired ? 'stopped working when the old certificate expired' : mine ? `stop working on ${dayFormat.format(new Date(mine.expiresAt))}` : 'stop working when the old certificate expires'}
          . Copy it again after this.
        </p>
      </ConfirmDialog>
    </Operate>
  )
}
