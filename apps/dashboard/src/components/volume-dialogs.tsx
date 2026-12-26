import { useId, useState, type ReactNode, type Ref } from 'react'
import {
  useAddVolume,
  useDeleteVolume,
  useGrowVolume,
  useMountVolume,
  useUnmountVolume,
  type Service,
  type Volume,
} from '@/api/api.gen'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { TextField } from '@/components/form-field'
import { Deploy } from '@/components/operate'
import { VolumeFields } from '@/components/volume-fields'
import { useApiForm } from '@/hooks/use-api-form'
import { formatBytes } from '@/lib/format'
import { identifierInput } from '@/lib/forms'
import { newVolumeOf, volumeLabels, whereIs } from '@/lib/volumes'

/** The button that gives a service a volume, and the dialog that asks where it's mounted and where its data goes. */
export function AddVolume({ service, onAdded }: { service: Service; onAdded: () => void }) {
  const add = useAddVolume()
  const form = useApiForm(volumeLabels())
  const id = useId()
  const [path, setPath] = useState('')
  // A new set of fields each time it's opened
  const [opened, setOpened] = useState(0)
  return (
    <Deploy>
      <ConfirmDialog
        label="Add volume"
        title={`Add a volume to ${service.name}`}
        intro={`What it writes there outlives its releases.${service.settings.replicas > 1 ? ' It runs one replica from then on, as one at a time can use a volume.' : ''} It gets the volume when its changes are deployed.`}
        confirm="Add volume"
        pendingLabel="Adding…"
        errorTitle="It wasn't added."
        formId={`${id}-form`}
        onOpen={() => {
          form.reset()
          setPath('')
          setOpened((n) => n + 1)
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

/** The dialog that changes where a service mounts one of its volumes, or mounts one it took off again. */
export function MountVolume({ ref, volume: v, service, path, onDone }: VolumeDialog & { service: Service; path?: string }) {
  const mount = useMountVolume()
  const form = useApiForm({ path: 'The folder' })
  const id = useId()
  return (
    <ConfirmDialog
      ref={ref}
      title={path ? `Change where ${v.name} is` : `Mount ${v.name} again`}
      intro={`${service.name} finds it there when its changes are deployed. What's in it stays as it is.`}
      confirm={path ? 'Change folder' : 'Mount volume'}
      pendingLabel="Saving…"
      errorTitle="It didn't change."
      formId={`${id}-form`}
      onOpen={form.reset}
      onConfirm={() =>
        form.submit((values) => mount.mutateAsync({ serviceId: service.id, volumeId: v.id, data: { path: String(values.get('path')).trim() } }))
      }
      onDone={onDone}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`Where ${v.name} is mounted`} onSubmit={(e) => e.preventDefault()}>
        <TextField
          id={`${id}-path`}
          name="path"
          label="Folder in the container"
          maxLength={256}
          pattern="/.*[^\/].*"
          {...identifierInput}
          className="font-mono"
          defaultValue={path}
          constraintMessage="Enter a folder's full path, such as /data."
          {...form.field('path')}
        />
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

/** The dialog that takes a volume off its service, which keeps it. */
export function UnmountVolume({ ref, volume: v, service, onDone }: VolumeDialog & { service: Service }) {
  const unmount = useUnmountVolume()
  return (
    <ConfirmDialog
      ref={ref}
      title={`Take ${v.name} off ${service.name}?`}
      intro={`${service.name} starts without it, and what's in it, once its changes are deployed. The volume stays, so you can mount it again.`}
      confirm="Take it off"
      pendingLabel="Taking it off…"
      errorTitle="It's still on."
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
      intro="It grows at once, with no deploy, where its storage class can. A disk never shrinks again."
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
          hint={`It has ${size} GiB now.`}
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
  const form = useApiForm({ name: 'The name' })
  const id = useId()
  const [typed, setTyped] = useState('')
  const held: ReactNode = v.usedBytes === undefined ? 'everything in it' : `the ${formatBytes(v.usedBytes)} in it`
  return (
    <ConfirmDialog
      ref={ref}
      title={`Delete ${v.name}?`}
      intro={
        <>
          Velrod deletes the volume {whereIs(v)}, with {held}. Nothing brings it back.
        </>
      }
      confirm="Delete volume"
      pendingLabel="Deleting…"
      destructive
      errorTitle="It wasn't deleted."
      formId={`${id}-form`}
      onOpen={() => {
        form.reset()
        setTyped('')
      }}
      onConfirm={() => form.submit(() => remove.mutateAsync({ volumeId: v.id }))}
      onDone={onDone}
    >
      <form id={`${id}-form`} ref={form.formRef} aria-label={`Delete ${v.name}`} onSubmit={(e) => e.preventDefault()}>
        <TextField
          id={`${id}-name`}
          name="name"
          label={`Type ${v.name} to delete it`}
          {...identifierInput}
          constraintMessage={`Type ${v.name}, as it's written.`}
          problem={typed.trim() === v.name || typed === '' ? undefined : `Type ${v.name}, as it's written.`}
          value={typed}
          onChange={(e) => setTyped(e.currentTarget.value)}
        />
        <div ref={form.announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}
