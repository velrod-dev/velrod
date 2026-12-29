import { useId, useState, type Ref } from 'react'
import { flushSync } from 'react-dom'
import {
  useAddVolume,
  useDeleteVolume,
  useGrowVolume,
  useMoveVolumes,
  useUnmountVolume,
  type Service,
  type Volume,
  type VolumeNode,
} from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { DeleteByName } from '@/components/delete-by-name'
import { TextField } from '@/components/form-field'
import { Deploy } from '@/components/operate'
import { NativeSelectOption } from '@/components/ui/native-select'
import { Picker, VolumeFields } from '@/components/volume-fields'
import { useApiForm } from '@/hooks/use-api-form'
import { formatBytes } from '@/lib/format'
import { newVolumeOf, nodeOption, volumeLabels } from '@/lib/volumes'

/**
 * The dialog that gives a service a volume, asking where it's mounted and where its data goes, with a button that opens it
 * unless ref does.
 */
export function AddVolume({ ref, service, onAdded }: { ref?: Ref<ConfirmDialogHandle>; service: Service; onAdded: () => void }) {
  const add = useAddVolume()
  const form = useApiForm(volumeLabels())
  const id = useId()
  const [path, setPath] = useState('')
  // A new set of fields each time it's opened
  const [opened, setOpened] = useState(0)
  return (
    <Deploy>
      <ConfirmDialog
        ref={ref}
        label={ref ? undefined : 'Add volume'}
        title={`Add a volume to ${service.name}`}
        intro={`What it writes there is kept across deploys.${service.settings.replicas > 1 ? ' It then runs one replica at most.' : ''}`}
        confirm="Add volume"
        pendingLabel="Adding…"
        errorTitle="It wasn't added."
        formId={`${id}-form`}
        onOpen={() => {
          form.reset()
          // At once, as the dialog opens on the first of them
          flushSync(() => {
            setPath('')
            setOpened((n) => n + 1)
          })
        }}
        onConfirm={() => form.submit((values) => add.mutateAsync({ serviceId: service.id, data: newVolumeOf(values) }))}
        onDone={onAdded}
      >
        <form id={`${id}-form`} ref={form.formRef} aria-label={`Add a volume to ${service.name}`} onSubmit={(e) => e.preventDefault()}>
          {/* Its cluster is read once the dialog is open, and not before */}
          {opened > 0 ? <VolumeFields key={opened} id={id} projectId={service.projectId} path={path} onPath={setPath} field={form.field} /> : null}
          <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
        </form>
      </ConfirmDialog>
    </Deploy>
  )
}

type VolumeDialog = { ref: Ref<ConfirmDialogHandle>; volume: Volume; onDone: () => void }

/**
 * The button and dialog that have a service's volumes move from the node they're on to another. All of them do, as a replica
 * needs them on one. onDone gets the name of the node.
 */
export function MoveVolumes({
  service: s,
  volume: v,
  nodes,
  onDone,
}: {
  service: Service
  volume: Volume
  // The cluster's other nodes, one of which can take them at least
  nodes: VolumeNode[]
  onDone: (to: string) => void
}) {
  const move = useMoveVolumes()
  const form = useApiForm({ nodeId: 'The node' })
  const id = useId()
  const going = s.volumes.filter((o) => o.nodeId && !o.deleting)
  const holds = going.reduce((sum, o) => sum + (o.usedBytes ?? 0), 0)
  const roomiest = nodes.filter((n) => !n.problem).reduce((a, b) => ((b.freeBytes ?? 0) > (a.freeBytes ?? 0) ? b : a))
  const several = going.length > 1
  return (
    <ConfirmDialog
      label="Move to another node…"
      title={`Move ${several ? `${s.name}'s volumes` : v.name} to another node`}
      intro={
        going.some((o) => o.made)
          ? `The next deploy stops ${s.name} while ${several ? `its ${going.length} volumes` : 'the volume'}${holds > 0 ? ` (${formatBytes(holds)})` : ''} ${several ? 'are' : 'is'} copied, then starts it on the new node. If the copy fails, it stays where it is.`
          : `${several ? 'They are' : 'It is'} empty, so nothing is copied.`
      }
      confirm="Save"
      pendingLabel="Saving…"
      errorTitle="It didn't change."
      formId={`${id}-form`}
      onOpen={form.reset}
      onConfirm={() =>
        form.submit(async (values) => {
          const nodeId = String(values.get('nodeId'))
          await move.mutateAsync({ serviceId: s.id, data: { nodeId } })
          return nodes.find((n) => n.id === nodeId)?.name ?? 'the other node'
        })
      }
      onDone={onDone}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`The node ${s.name}'s volumes move to`} onSubmit={(e) => e.preventDefault()}>
        <Picker id={`${id}-node`} name="nodeId" label="Node" hint={`${s.name} runs on the node you pick.`} defaultValue={roomiest.id} {...form.field('nodeId')}>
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

/** The dialog that detaches a volume from its service, which keeps it. */
export function UnmountVolume({ ref, volume: v, service, onDone }: VolumeDialog & { service: Service }) {
  const unmount = useUnmountVolume()
  return (
    <ConfirmDialog
      ref={ref}
      title={`Detach ${v.name} from ${service.name}?`}
      intro="Its data is kept, and you can mount it again."
      confirm="Detach"
      pendingLabel="Detaching…"
      errorTitle="It's still attached."
      onConfirm={() => unmount.mutateAsync({ serviceId: service.id, volumeId: v.id })}
      onDone={onDone}
    />
  )
}

/** The dialog that makes a storage class's disk larger. */
export function GrowVolume({ ref, volume: v, onDone }: VolumeDialog) {
  const grow = useGrowVolume()
  const form = useApiForm({ sizeGiB: 'The size' })
  const id = useId()
  const size = v.sizeGiB ?? 0
  return (
    <ConfirmDialog
      ref={ref}
      title={`Make ${v.name} larger`}
      intro="It grows right away. A disk can't shrink."
      confirm="Make it larger"
      pendingLabel="Growing…"
      errorTitle="It didn't grow."
      formId={`${id}-form`}
      onOpen={form.reset}
      onConfirm={() => form.submit((values) => grow.mutateAsync({ volumeId: v.id, data: { sizeGiB: Number(values.get('sizeGiB')) } }))}
      onDone={onDone}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`How large ${v.name} is`} onSubmit={(e) => e.preventDefault()}>
        <TextField
          id={`${id}-size`}
          name="sizeGiB"
          label="Size, in GiB"
          hint={`${size} GiB now.`}
          type="number"
          inputMode="numeric"
          min={size + 1}
          max={65536}
          step={1}
          className="w-40"
          constraintMessage={`Enter from ${size + 1} to 65536 GiB.`}
          {...form.field('sizeGiB')}
        />
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

/** The dialog that deletes a volume with everything in it, once its name is typed, as nothing brings it back. */
export function DeleteVolume({ ref, volume: v, onDone }: VolumeDialog) {
  const remove = useDeleteVolume()
  const held = v.usedBytes === undefined ? 'everything in it' : `the ${formatBytes(v.usedBytes)} in it`
  return (
    <DeleteByName
      ref={ref}
      name={v.name}
      title={`Delete ${v.name}?`}
      intro={`This deletes ${held}. You can't undo it.`}
      confirm="Delete volume"
      pendingLabel="Deleting…"
      errorTitle="It wasn't deleted."
      onConfirm={() => remove.mutateAsync({ volumeId: v.id })}
      onDone={onDone}
    />
  )
}
