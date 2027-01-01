import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { HardDriveIcon } from 'lucide-react'
import { useId, useRef, useState, type FormEvent } from 'react'
import { useMountVolume, type Project, type Service, type Volume, type VolumeHistory, type VolumeOptions, type VolumeRange } from '@/api/api.gen'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { FormErrors, TextField } from '@/components/form-field'
import { MetricChart } from '@/components/metric-chart'
import { Notice } from '@/components/notice'
import { RangePicker } from '@/components/range-picker'
import { OnNode, Place } from '@/components/service-node'
import { SettingsLayout, SettingsSection } from '@/components/settings-section'
import { Button } from '@/components/ui/button'
import { AddVolume, DeleteVolume, GrowVolume, UnmountVolume } from '@/components/volume-dialogs'
import { useAllowed } from '@/hooks/use-allowed'
import { useApiForm } from '@/hooks/use-api-form'
import { useRefreshServices } from '@/hooks/use-refresh-services'
import { formatBytes } from '@/lib/format'
import { identifierInput } from '@/lib/forms'
import { rangeWords } from '@/lib/metrics'
import { textLink } from '@/lib/styles'
import { templated } from '@/lib/templates'
import { historyRows, maxVolumes, mountsOf, mountsVolumes, moveText, nodeSection, tiedNode, volumeHistoryQuery, volumeOptionsQuery, volumeRanges, volumeSection } from '@/lib/volumes'
import { cn } from '@/lib/utils'

// The sections each volume has, by what follows its own ID in theirs
const parts = { space: 'Disk space', location: 'Disk location', path: 'Mount path', remove: 'Remove volume' }
const partOf = (v: Volume, part: keyof typeof parts) => ({ id: `${volumeSection(v)}-${part}`, title: parts[part] })

/**
 * What the service keeps across its releases: for each volume, how much it holds over time and which disk it's on, and for
 * those who may deploy, where it's mounted and taking it off. Those are staged; deleting and growing aren't.
 */
export function ServiceVolumes({ project, service: s }: { project: Project; service: Service }) {
  const canDeploy = useAllowed('deploy') && !s.deleting && !project.deleting
  // What's made from a template keeps its data where that has it
  const canMount = canDeploy && !templated(s)
  const refresh = useRefreshServices(project.id)
  const [notice, setNotice] = useState('')
  const introRef = useRef<HTMLParagraphElement>(null)
  const { volumes } = s
  const options = useQuery({ ...volumeOptionsQuery(project.id), enabled: volumes.length > 0 })
  const intro = [
    volumes.length === 0 && 'No volumes yet. What it writes is lost with each deploy.',
    mountsVolumes(s) && 'Each deploy and restart stops the service for a few seconds.',
    canMount && volumes.length >= maxVolumes && `${maxVolumes} volumes at most.`,
  ].filter(Boolean)
  const changed = (message: string) => {
    setNotice(message)
    refresh(s.id)
  }
  const shown = canMount ? (['space', 'location', 'path', 'remove'] as const) : (['space', 'location'] as const)
  // A lone volume's own sections are listed too, and of several, only the volumes
  const listed = volumes.map((v) => ({
    id: volumeSection(v),
    title: v.name,
    icon: HardDriveIcon,
    sections: volumes.length === 1 ? shown.map((p) => partOf(v, p)) : undefined,
  }))
  return (
    <SettingsLayout sections={listed}>
      <Notice message={notice} />
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3">
        <p ref={introRef} tabIndex={-1} className="min-w-0 flex-1 basis-56 text-sm text-pretty text-muted-foreground outline-none">
          {intro.join(' ')}
        </p>
        {canMount && volumes.length < maxVolumes ? <AddVolume service={s} onAdded={() => changed('Volume added. Deploy to apply it.')} /> : null}
      </div>
      {volumes.map((v) => (
        <VolumeSettings
          key={v.id}
          volume={v}
          service={s}
          options={options.data}
          canChange={canDeploy && !v.deleting}
          canMount={canMount && !v.deleting}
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

function VolumeSettings({ volume: v, service: s, options, canChange, canMount, onChanged, onDeleted }: VolumeProps & { canMount: boolean; onDeleted: () => void }) {
  const id = volumeSection(v)
  const mounts = mountsOf(s, v)
  return (
    <section id={id} aria-labelledby={`${id}-heading`} className="flex flex-col gap-6">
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
      {canMount ? (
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
      hint="How much of its disk this volume uses."
      action={used === undefined ? null : <RangePicker value={range} ranges={volumeRanges} onChange={setRange} />}
    >
      {used === undefined ? <p className="text-sm">Not read yet.</p> : <Growth volume={v} used={used} range={range} history={history.data} />}
    </SettingsSection>
  )
}

// The line the volume's size drew over the range, out of the whole disk it's on, over its size now and how far apart its ends are
function Growth({ volume: v, used, range, history }: { volume: Volume; used: number; range: VolumeRange; history?: VolumeHistory }) {
  // The last range's readings still show while the new one's are on their way, and are no measure of it
  const known = history?.range === range ? history.readings : undefined
  const { rows, from, step } = historyRows(used, range, known ?? [])
  const grew = used - (rows[0].used ?? used)
  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-col gap-1.5 text-sm text-muted-foreground tabular-nums">
        <p>
          <span className="text-2xl leading-none font-medium text-foreground">{formatBytes(used)}</span>
          {v.capacityBytes ? ` of ${formatBytes(v.capacityBytes)}` : ''}
        </p>
        {/* Only once its history says so: the line is level until then too. One that was never read has none */}
        <p className="min-h-lh">
          {known || !v.readAt ? `${grew === 0 ? 'No change' : `${grew > 0 ? '+' : '−'}${formatBytes(Math.abs(grew))}`} in the last ${rangeWords[range]}` : null}
        </p>
      </div>
      <MetricChart
        title={`${v.name}'s disk space`}
        heading="h5"
        hideCaption
        series={[{ key: 'used', label: 'Used', color: 'var(--chart-1)', total: v.capacityBytes }]}
        rows={rows}
        from={from}
        to={rows.at(-1)!.t + step}
        step={step}
        // Until its disk's size is known, a little above the most it held
        scale={v.capacityBytes ? { max: v.capacityBytes, base: 1024 } : { least: Math.max(1000, ...rows.map((r) => (r.used ?? 0) * 1.2)), base: 1024 }}
        format={formatBytes}
      />
    </div>
  )
}

// Which node's disk, or which storage class's, the volume is on. It's on the node its service runs on, so the service is what
// moves, in its settings
function DiskLocation({ volume: v, service: s, options, canChange, onChanged }: VolumeProps) {
  const growRef = useRef<ConfirmDialogHandle>(null)
  const section = { ...partOf(v, 'location'), heading: 'h4' as const }
  if (v.storageClass) {
    const grows = options?.storageClasses.some((c) => c.name === v.storageClass && c.grows)
    return (
      <>
        <SettingsSection
          {...section}
          hint={<Place name={v.storageClass} detail={`Storage class, ${v.sizeGiB} GiB disk`} />}
          action={
            canChange && grows ? (
              <Button variant="outline" onClick={() => growRef.current?.open()}>
                Make larger…
              </Button>
            ) : null
          }
        />
        <GrowVolume ref={growRef} volume={v} onDone={() => onChanged(`${v.name} is larger.`)} />
      </>
    )
  }
  if (!v.nodeId || !v.nodeName) {
    return <SettingsSection {...section} hint={<Place name="Not placed yet" detail="The first deploy picks the node with the most free space." />} />
  }
  const moving = moveText(s)
  return (
    <SettingsSection
      {...section}
      hint={<OnNode node={{ id: v.nodeId, name: v.nodeName }} nodes={options?.nodes} />}
      action={
        moving ? (
          <p className="text-sm text-pretty wrap-anywhere">{moving}</p>
        ) : canChange && tiedNode(s) ? (
          <Link
            to="/projects/$projectId"
            params={{ projectId: s.projectId }}
            search={(prev) => ({ ...prev, tab: 'settings' as const })}
            hash={nodeSection.id}
            className={cn(textLink(true), 'text-sm')}
          >
            Move the service in Settings
          </Link>
        ) : null
      }
    />
  )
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
