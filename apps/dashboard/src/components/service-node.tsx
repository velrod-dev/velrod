import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { TriangleAlertIcon } from 'lucide-react'
import { useId, type ReactNode } from 'react'
import { useMoveVolumes, type Service, type VolumeNode } from '@/api/api.gen'
import { ConfirmDialog } from '@/components/confirm-dialog'
import { SettingsSection } from '@/components/settings-section'
import { Button } from '@/components/ui/button'
import { NativeSelectOption } from '@/components/ui/native-select'
import { Picker } from '@/components/volume-fields'
import { useApiForm } from '@/hooks/use-api-form'
import { useStaged } from '@/hooks/use-staged'
import { formatBytes, nameList } from '@/lib/format'
import { nodeSection } from '@/lib/service-draft'
import { nearlyFull } from '@/lib/states'
import { textLink } from '@/lib/styles'
import { comingMove, moveText, nodeOption, volumeOptionsQuery, type TiedNode } from '@/lib/volumes'

/** The node a service runs on because its volumes are on that node's disk, and moving it, with them, to another. */
export function ServiceNode({ service: s, node, onSaved }: { service: Service; node: TiedNode; onSaved: (message: string) => void }) {
  const options = useQuery(volumeOptionsQuery(s.projectId)).data
  return (
    <SettingsSection
      {...nodeSection}
      hint={<OnNode node={node} nodes={options?.nodes} />}
      action={
        <Move
          service={s}
          from={node}
          nodes={options?.nodes}
          problem={options?.problem}
          onSaved={() => {
            onSaved('Saved and staged. Deploy to apply it.')
            // The button that had focus goes, as the move is staged now
            document.getElementById(`${nodeSection.id}-heading`)?.focus()
          }}
        />
      }
    />
  )
}

/** Where something is, as its section's hint: its name, over what there is to say of it. */
export function Place({ name, detail }: { name: ReactNode; detail?: ReactNode }) {
  return (
    <span className="mt-1 flex flex-col gap-1 tabular-nums">
      <span className="font-medium wrap-anywhere text-foreground">{name}</span>
      {detail}
    </span>
  )
}

/** The Place of what's on a node: a link to it, and how much of its disk is free once that's known. */
export function OnNode({ node: { id, name }, nodes }: { node: TiedNode; nodes?: VolumeNode[] }) {
  const { freeBytes, sizeBytes } = nodes?.find((n) => n.id === id) ?? {}
  const full = sizeBytes !== undefined && freeBytes !== undefined && 1 - freeBytes / sizeBytes >= nearlyFull
  return (
    <Place
      name={
        <Link to="/nodes/$nodeId" params={{ nodeId: id }} className={textLink(true)}>
          {name}
        </Link>
      }
      detail={
        freeBytes === undefined ? null : (
          <span className="flex items-center gap-1.5">
            {full ? <TriangleAlertIcon role="img" aria-label="Nearly full" className="size-4 shrink-0 text-warning" /> : null}
            {formatBytes(freeBytes)} free{sizeBytes ? ` of ${formatBytes(sizeBytes)}` : ''}
          </span>
        )
      }
    />
  )
}

// The service's move to another node: on its way, staged, or to ask for, unless no other node can take it
function Move({ service: s, from, nodes, problem, onSaved }: { service: Service; from: TiedNode; nodes?: VolumeNode[]; problem?: string; onSaved: () => void }) {
  const { discard } = useStaged()
  const text = moveText(s)
  const coming = comingMove(s)
  if (coming) {
    return (
      <p className="text-sm text-pretty wrap-anywhere">
        {text}{' '}
        <Link
          to="/projects/$projectId"
          params={{ projectId: s.projectId }}
          search={(prev) => ({ ...prev, tab: 'logs' as const, release: coming.id })}
          className={textLink(true)}
        >
          View progress
        </Link>
      </p>
    )
  }
  if (text) {
    const change = s.changes.find((c) => c.what === 'node')
    return (
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <p className="text-sm text-pretty wrap-anywhere">{text}</p>
        {change ? (
          <Button variant="outline" onClick={() => discard({ service: s, change })}>
            Discard…
          </Button>
        ) : null}
      </div>
    )
  }
  if (!nodes) return null
  const others = nodes.filter((n) => n.id !== from.id)
  const why = problem
    ? problem
    : others.length === 0
      ? 'There is no other node to move it to.'
      : others.every((n) => n.problem)
        ? `No other node can take it: ${nameList(others.map(nodeOption))}.`
        : undefined
  if (why) return <p className="max-w-prose text-sm text-pretty wrap-anywhere text-muted-foreground">{why}</p>
  return <MoveService service={s} nodes={others} onDone={onSaved} />
}

// The button and dialog that have the next deploy move the service to one of the nodes, which at least one can take it. All of
// its volumes on a node go with it, as its replica needs them on one
function MoveService({ service: s, nodes, onDone }: { service: Service; nodes: VolumeNode[]; onDone: () => void }) {
  const move = useMoveVolumes()
  const form = useApiForm({ nodeId: 'The node' })
  const id = useId()
  const going = s.volumes.filter((v) => v.nodeId && !v.deleting)
  const holds = going.reduce((sum, v) => sum + (v.usedBytes ?? 0), 0)
  const roomiest = nodes.filter((n) => !n.problem).reduce((a, b) => ((b.freeBytes ?? 0) > (a.freeBytes ?? 0) ? b : a))
  const several = going.length > 1
  return (
    <ConfirmDialog
      label="Move to another node…"
      title={`Move ${s.name} to another node`}
      intro={
        going.some((v) => v.made)
          ? `The next deploy stops ${s.name} while its ${several ? `${going.length} volumes are` : 'volume is'} copied${holds > 0 ? ` (${formatBytes(holds)})` : ''}, then starts it on the new node. If the copy fails, it stays where it is.`
          : `Its ${several ? 'volumes are' : 'volume is'} empty, so nothing is copied.`
      }
      confirm="Save"
      pendingLabel="Saving…"
      errorTitle="It didn't change."
      formId={`${id}-form`}
      onOpen={form.reset}
      onConfirm={() => form.submit((values) => move.mutateAsync({ serviceId: s.id, data: { nodeId: String(values.get('nodeId')) } }))}
      onDone={onDone}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`The node ${s.name} moves to`} onSubmit={(e) => e.preventDefault()}>
        <Picker
          id={`${id}-node`}
          name="nodeId"
          label="Node"
          hint={`Its ${several ? 'volumes go' : 'volume goes'} with it.`}
          defaultValue={roomiest.id}
          {...form.field('nodeId')}
        >
          {nodes.map((n) => (
            <NativeSelectOption key={n.id} value={n.id} disabled={!!n.problem}>
              {nodeOption(n)}
            </NativeSelectOption>
          ))}
        </Picker>
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}
