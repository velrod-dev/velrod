import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { HardDriveIcon, TriangleAlertIcon } from 'lucide-react'
import { useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { useMountVolume, type Project, type Service, type Volume, type VolumeHistory, type VolumeOptions, type VolumeRange } from '@/api/api.gen'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { FormErrors, TextField } from '@/components/form-field'
import { MetricChart } from '@/components/metric-chart'
import { Notice } from '@/components/notice'
import { RangePicker } from '@/components/range-picker'
import { SettingsLayout, SettingsSection } from '@/components/settings-section'
import { Button } from '@/components/ui/button'
import { AddVolume, DeleteVolume, GrowVolume, MoveVolumes, UnmountVolume } from '@/components/volume-dialogs'
import { useAllowed } from '@/hooks/use-allowed'
import { useApiForm } from '@/hooks/use-api-form'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { useStaged } from '@/hooks/use-staged'
import { formatBytes, nameList } from '@/lib/format'
import { identifierInput } from '@/lib/forms'
import { rangeWords } from '@/lib/metrics'
import { releaseOver } from '@/lib/services'
import { nearlyFull } from '@/lib/states'
import { textLink } from '@/lib/styles'
import { historyRows, maxVolumes, mountsOf, mountsVolumes, nodeOption, volumeHistoryQuery, volumeOptionsQuery, volumeRanges, volumeSection } from '@/lib/volumes'

// The sections each volume has, by what follows its own ID in theirs
const parts = { space: 'Disk space', location: 'Disk location', path: 'Mount path', remove: 'Remove volume' }
const partOf = (v: Volume, part: keyof typeof parts) => ({ id: `${volumeSection(v)}-${part}`, title: parts[part] })

/**
 * What the service keeps across its releases: for each volume, how much it holds over time and which disk it's on, and for
 * those who may deploy, where it's mounted, moving it and taking it off. Those are staged; deleting and growing aren't.
 */
export function ServiceVolumes({ project, service: s }: { project: Project; service: Service }) {
  const canDeploy = useAllowed('deploy') && !s.deleting && !project.deleting
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const introRef = useRef<HTMLParagraphElement>(null)
  const { volumes } = s
  const options = useQuery({ ...volumeOptionsQuery(project.id), enabled: volumes.length > 0 })
  const intro = [
    volumes.length === 0 && 'No volumes yet. What it writes is lost with each deploy.',
    mountsVolumes(s) && 'Each deploy and restart stops the service for a few seconds.',
    canDeploy && volumes.length >= maxVolumes && `${maxVolumes} volumes at most.`,
  ].filter(Boolean)
  const changed = (message: string) => {
    setNotice(message)
    refresh(s.id)
  }
  const shown = canDeploy ? (['space', 'location', 'path', 'remove'] as const) : (['space', 'location'] as const)
  return (
    // A lone volume's sections are what there is to go to, and of several, the volumes
    <SettingsLayout sections={volumes.length === 1 ? shown.map((p) => partOf(volumes[0], p)) : volumes.map((v) => ({ id: volumeSection(v), title: v.name }))}>
      <Notice message={notice} />
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3">
        <p ref={introRef} tabIndex={-1} className="min-w-0 flex-1 basis-56 text-sm text-pretty text-muted-foreground outline-none">
          {intro.join(' ')}
        </p>
        {canDeploy && volumes.length < maxVolumes ? <AddVolume service={s} onAdded={() => changed('Volume added. Deploy to apply it.')} /> : null}
      </div>
      {volumes.map((v) => (
        <VolumeSettings
          key={v.id}
          volume={v}
          service={s}
          options={options.data}
          canChange={canDeploy && !v.deleting}
          onChanged={changed}
          // Its sections go, and what held focus with them
          onDeleted={() => {
            changed(`Deleting ${v.name}.`)
            introRef.current?.focus()
          }}
        />
      ))}
    </SettingsLayout>
  )
}

type VolumeProps = { volume: Volume; service: Service; options?: VolumeOptions; canChange: boolean; onChanged: (message: string) => void }

function VolumeSettings({ volume: v, service: s, options, canChange, onChanged, onDeleted }: VolumeProps & { onDeleted: () => void }) {
  const id = volumeSection(v)
  const mounts = mountsOf(s, v)
  return (
    <section id={id} aria-labelledby={`${id}-heading`} className="flex scroll-mt-28 flex-col gap-6">
      <header className="flex items-start gap-3">
        <HardDriveIcon aria-hidden="true" className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
        <div className="flex min-w-0 flex-col gap-1">
          <h3 id={`${id}-heading`} tabIndex={-1} className="text-base font-medium wrap-anywhere outline-none">
            {v.name}
          </h3>
          <p className="text-sm text-pretty text-muted-foreground">{mountText(v, mounts)}</p>
          {v.problem ? <p className="text-sm text-pretty wrap-anywhere">{v.problem}</p> : null}
        </div>
      </header>
      <DiskSpace volume={v} />
      <DiskLocation volume={v} service={s} options={options} canChange={canChange} onChanged={onChanged} />
      {canChange ? (
        <>
          <MountPath volume={v} service={s} path={mounts.draft} onChanged={onChanged} />
          <RemoveVolume volume={v} service={s} mounts={mounts} onChanged={onChanged} onDeleted={onDeleted} />
        </>
      ) : null}
    </section>
  )
}

// Where the service mounts the volume now, and what the deploy on its way changes of that, or else the next, as a sentence
function mountText(v: Volume, { live, coming, draft, release }: ReturnType<typeof mountsOf>) {
  const deploying = release !== undefined && coming !== live
  const next = deploying ? coming : draft
  const [from, until] = deploying ? [`once v${release} is live`, `until v${release} is live`] : ['from the next deploy on', 'until the next deploy']
  if (v.deleting) return 'Being deleted.'
  if (!live && !next) return 'Not mounted. Its data is kept.'
  const path = (at?: string) => <span className="font-mono text-[0.8125rem] wrap-anywhere text-foreground">{at}</span>
  if (!live) return <>Mounted at {path(next)} {from}.</>
  if (next === live) return <>Mounted at {path(live)}.</>
  return <>Mounted at {path(live)} {until}{next ? <>, then at {path(next)}</> : null}.</>
}

// How much the volume holds, and how that grew over a range
function DiskSpace({ volume: v }: { volume: Volume }) {
  const [range, setRange] = useState<VolumeRange>('24h')
  const history = useQuery(volumeHistoryQuery(v, range))
  // One no deploy made holds nothing
  const used = v.made ? v.usedBytes : 0
  return (
    <SettingsSection
      {...partOf(v, 'space')}
      heading="h4"
      hint="How much this volume holds over time."
      action={used === undefined ? null : <RangePicker value={range} ranges={volumeRanges} onChange={setRange} />}
    >
      {used === undefined ? <p className="text-sm">Not read yet.</p> : <Growth volume={v} used={used} range={range} history={history.data} />}
    </SettingsSection>
  )
}

// The line the volume's size drew over the range, over its size now and how far apart its ends are
function Growth({ volume: v, used, range, history }: { volume: Volume; used: number; range: VolumeRange; history?: VolumeHistory }) {
  // The last range's readings still show while the new one's are on their way, and are no measure of it
  const { rows, from, step } = historyRows(used, range, history?.range === range ? history.readings : [])
  const grew = used - (rows[0].used ?? used)
  return (
    <div className="flex flex-col gap-5">
      <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <span className="text-2xl leading-none font-medium tabular-nums">{formatBytes(used)}</span>
        <span className="text-sm text-muted-foreground tabular-nums">
          {grew === 0 ? 'No change' : `${grew > 0 ? '+' : '−'}${formatBytes(Math.abs(grew))}`} in the last {rangeWords[range]}
        </span>
      </p>
      <MetricChart
        title={`${v.name}'s disk space`}
        heading="h5"
        hideCaption
        series={[{ key: 'used', label: 'Used', color: 'var(--chart-1)', total: v.capacityBytes }]}
        rows={rows}
        from={from}
        to={rows.at(-1)!.t + step}
        step={step}
        // A little above the most it held, so a small volume's line isn't flat on the axis
        scale={{ least: Math.max(1000, ...rows.map((r) => (r.used ?? 0) * 1.2)), base: 1024 }}
        format={formatBytes}
      />
    </div>
  )
}

// Which node's disk, or which storage class's, the volume is on, and having it on another
function DiskLocation({ volume: v, service: s, options, canChange, onChanged }: VolumeProps) {
  const growRef = useRef<ConfirmDialogHandle>(null)
  const node = options?.nodes.find((n) => n.id === v.nodeId)
  const section = (hint: string, name: ReactNode, detail: ReactNode, change?: ReactNode) => (
    <SettingsSection {...partOf(v, 'location')} heading="h4" hint={hint}>
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-4">
        <div className="flex min-w-0 flex-col gap-1.5">
          <p className="text-base font-medium wrap-anywhere">{name}</p>
          {detail ? <p className="text-sm text-pretty text-muted-foreground tabular-nums">{detail}</p> : null}
        </div>
        {change}
      </div>
    </SettingsSection>
  )
  if (v.storageClass) {
    const grows = options?.storageClasses.some((c) => c.name === v.storageClass && c.grows)
    return (
      <>
        {section(
          'The storage class this volume uses.',
          v.storageClass,
          `${v.sizeGiB} GiB disk`,
          canChange && grows ? (
            <Button variant="outline" onClick={() => growRef.current?.open()}>
              Make larger…
            </Button>
          ) : null,
        )}
        <GrowVolume ref={growRef} volume={v} onDone={() => onChanged(`${v.name} is larger.`)} />
      </>
    )
  }
  if (!v.nodeId) return section('The node that stores this volume.', 'Not placed yet', 'The first deploy picks the node with the most free space.')
  const full = node?.sizeBytes !== undefined && node.freeBytes !== undefined && 1 - node.freeBytes / node.sizeBytes >= nearlyFull
  return section(
    'The node that stores this volume.',
    <Link to="/nodes/$nodeId" params={{ nodeId: v.nodeId }} className={textLink(true)}>
      {v.nodeName}
    </Link>,
    node?.freeBytes === undefined ? null : (
      <span className="flex items-center gap-1.5">
        {full ? <TriangleAlertIcon role="img" aria-label="Nearly full" className="size-4 shrink-0 text-warning" /> : null}
        {formatBytes(node.freeBytes)} free{node.sizeBytes ? ` of ${formatBytes(node.sizeBytes)}` : ''}
      </span>
    ),
    <Relocation volume={v} service={s} options={options} canChange={canChange} onChanged={onChanged} />,
  )
}

// The volume's move to another node: on its way, staged, or to ask for, unless no other node can take it
function Relocation({ volume: v, service: s, options, canChange, onChanged }: VolumeProps) {
  const { discard } = useStaged()
  const { latest } = s
  if (latest?.moveTo && latest.moveTo !== v.nodeName && !releaseOver(latest)) {
    return (
      <p className="text-sm text-pretty wrap-anywhere">
        Moving to {latest.moveTo}.{' '}
        <Link
          to="/projects/$projectId"
          params={{ projectId: s.projectId }}
          search={(prev) => ({ ...prev, tab: 'logs' as const, release: latest.id })}
          className={textLink(true)}
        >
          View progress
        </Link>
      </p>
    )
  }
  if (s.moveTo) {
    const change = s.changes.find((c) => c.what === 'node')
    return (
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <p className="text-sm text-pretty wrap-anywhere">Moves to {s.moveTo} on the next deploy.</p>
        {canChange && change ? (
          <Button variant="outline" onClick={() => discard({ service: s, change })}>
            Discard…
          </Button>
        ) : null}
      </div>
    )
  }
  if (!canChange || !options) return null
  const others = options.nodes.filter((n) => n.id !== v.nodeId)
  const why = options.problem
    ? options.problem
    : others.length === 0
      ? 'There is no other node to move it to.'
      : others.every((n) => n.problem)
        ? `No other node can take it: ${nameList(others.map(nodeOption))}.`
        : undefined
  if (why) return <p className="max-w-prose text-sm text-pretty wrap-anywhere text-muted-foreground">{why}</p>
  return <MoveVolumes service={s} volume={v} nodes={others} onDone={() => onChanged('Saved and staged. Deploy to apply it.')} />
}

// Where the service mounts the volume, which saving stages
function MountPath({ volume: v, service: s, path, onChanged }: { volume: Volume; service: Service; path?: string; onChanged: (message: string) => void }) {
  const mount = useMountVolume()
  const form = useApiForm({ path: 'The mount path' })
  const id = useId()
  const [value, setValue] = useState(path ?? '')
  // Follows what's saved, whoever changed it, without losing the field that has focus
  const [saved, setSaved] = useState(path)
  if (saved !== path) {
    setSaved(path)
    setValue(path ?? '')
  }
  const idle = mount.isPending || value.trim() === path
  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (idle) return
    form.start()
    mount.mutate(
      { serviceId: s.id, volumeId: v.id, data: { path: value.trim() } },
      { onSuccess: () => onChanged('Saved and staged. Deploy to apply it.'), onError: form.fail },
    )
  }
  return (
    <SettingsSection {...partOf(v, 'path')} heading="h4" hint="The folder inside the container.">
      <form ref={form.formRef} aria-label={`Where ${v.name} is mounted`} onSubmit={submit} className="flex flex-col gap-3">
        <FormErrors title="Couldn't save the mount path" errors={form.errors} />
        <TextField
          id={`${id}-path`}
          name="path"
          label="Mount path"
          hideLabel
          maxLength={256}
          pattern="/.*[^\/].*"
          {...identifierInput}
          className="font-mono"
          placeholder="/data"
          constraintMessage="Enter a folder's full path, such as /data."
          value={value}
          onChange={(e) => setValue(e.currentTarget.value)}
          action={
            <Button type="submit" aria-disabled={idle} className="h-9 aria-disabled:opacity-50 pointer-coarse:h-12">
              {mount.isPending ? 'Saving…' : path ? 'Save' : 'Mount'}
            </Button>
          }
          {...form.field('path')}
        />
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </SettingsSection>
  )
}

// Taking the volume off the service, which keeps it, or once nothing mounts it, deleting it
function RemoveVolume({
  volume: v,
  service: s,
  mounts,
  onChanged,
  onDeleted,
}: {
  volume: Volume
  service: Service
  mounts: ReturnType<typeof mountsOf>
  onChanged: (message: string) => void
  onDeleted: () => void
}) {
  const unmountRef = useRef<ConfirmDialogHandle>(null)
  const deleteRef = useRef<ConfirmDialogHandle>(null)
  return (
    <SettingsSection
      {...partOf(v, 'remove')}
      heading="h4"
      hint={mounts.used ? 'Detaching keeps its data. Detach it and deploy before deleting it.' : 'Deletes the volume and its data for good.'}
    >
      <div className="flex flex-wrap gap-3">
        {mounts.draft ? (
          <Button variant="outline" onClick={() => unmountRef.current?.open()}>
            Detach…
          </Button>
        ) : null}
        {mounts.used ? null : (
          <Button variant="destructive" onClick={() => deleteRef.current?.open()}>
            Delete volume…
          </Button>
        )}
        {mounts.used && !mounts.draft ? <p className="text-sm text-muted-foreground">Detached on the next deploy.</p> : null}
      </div>
      <UnmountVolume ref={unmountRef} volume={v} service={s} onDone={() => onChanged('Volume detached. Deploy to apply it.')} />
      <DeleteVolume ref={deleteRef} volume={v} onDone={onDeleted} />
    </SettingsSection>
  )
}
