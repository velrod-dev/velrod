import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import type { Volume } from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { FieldErrorText, TextField } from '@/components/form-field'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { identifierInput } from '@/lib/forms'
import { fieldSelect } from '@/lib/styles'
import { nodeOption, volumeOptionsQuery, volumesQuery, whereIs, type VolumePlace } from '@/lib/volumes'

// What useApiForm gives a form's fields, by name
export type FormField = (name: string) => { serverError?: string; onEdit?: (name: string) => void }

type PlaceProps = {
  id: string
  // Before each field's name, as the API names it, such as volumes[0].
  prefix?: string
  projectId: string
  field: FormField
}

/**
 * What a new volume is: the folder it's mounted at, and where its data goes, which can be a volume the project kept. The fields
 * are read as the form is submitted, with newVolumeOf.
 */
export function VolumeFields({
  path,
  onPath,
  pathHint = 'The folder inside the container, such as /data.',
  ...place
}: PlaceProps & {
  path: string
  onPath: (path: string) => void
  pathHint?: string
}) {
  const { id, prefix = '', projectId, field } = place
  const { data: kept = [] } = useQuery({
    ...volumesQuery(),
    select: (list) => list.filter((v) => v.projectId === projectId && !v.serviceId && !v.deleting),
  })
  return (
    <div className="flex flex-col gap-5">
      <TextField
        id={`${id}-path`}
        name={`${prefix}path`}
        label="Mount path"
        hint={pathHint}
        maxLength={256}
        pattern="/.*[^\/].*"
        {...identifierInput}
        className="font-mono"
        placeholder="/data"
        constraintMessage="Enter a folder's full path, such as /data."
        value={path}
        onChange={(e) => onPath(e.currentTarget.value)}
        {...field(`${prefix}path`)}
      />
      <VolumePlaceFields {...place} kept={kept} />
    </div>
  )
}

const none: Volume[] = []

/**
 * Where a volume's data goes. A node's disk is the usual place, so the others are offered only where there are any: a storage
 * class of the cluster, or one of the kept volumes given. The fields are read with volumePlaceOf, but for a kept one.
 */
export function VolumePlaceFields({ id, prefix = '', projectId, field, kept = none }: PlaceProps & { kept?: Volume[] }) {
  const options = useQuery(volumeOptionsQuery(projectId))
  const classes = options.data?.storageClasses ?? []
  const [chosen, setPlace] = useState<VolumePlace>('node')
  const choices: Choice<VolumePlace>[] = [
    { value: 'node', label: "On a node's disk", description: "Shares the node's disk. The service runs on that node." },
    ...(classes.length > 0
      ? [{ value: 'class' as const, label: 'On a disk of a storage class', description: 'A separate disk, of the size you choose.' }]
      : []),
    ...(kept.length > 0
      ? [{ value: 'kept' as const, label: 'In a volume the project kept', description: 'With the data of a service that was deleted.' }]
      : []),
  ]
  const place = choices.some((c) => c.value === chosen) ? chosen : 'node'
  return (
    <div className="flex flex-col gap-5">
      {choices.length > 1 ? (
        <ChoiceGroup<VolumePlace> id={`${id}-place`} name={`${prefix}place`} legend="Where its data goes" choices={choices} defaultValue="node" onChoose={setPlace} />
      ) : null}
      {place === 'node' ? (
        <Picker
          id={`${id}-node`}
          name={`${prefix}nodeId`}
          label="Node"
          hint={
            options.isError
              ? "Velrod couldn't read the nodes, so the deploy picks one."
              : (options.data?.problem ?? 'You can move the service to another node later.')
          }
          {...field(`${prefix}nodeId`)}
        >
          <NativeSelectOption value="">
            {options.isPending ? 'Whichever has the most free disk (reading the nodes…)' : 'Whichever has the most free disk'}
          </NativeSelectOption>
          {options.data?.nodes.map((n) => (
            <NativeSelectOption key={n.id} value={n.id} disabled={!!n.problem}>
              {nodeOption(n)}
            </NativeSelectOption>
          ))}
        </Picker>
      ) : place === 'class' ? (
        <>
          <Picker
            id={`${id}-class`}
            name={`${prefix}storageClass`}
            label="Storage class"
            hint="Decides which nodes can reach the disk."
            defaultValue={classes.find((c) => c.default)?.name}
            {...field(`${prefix}storageClass`)}
          >
            {classes.map((c) => (
              <NativeSelectOption key={c.name} value={c.name}>
                {c.name}
                {c.default ? ", the cluster's default" : ''}
                {c.grows ? '' : ", which can't grow later"}
              </NativeSelectOption>
            ))}
          </Picker>
          <TextField
            id={`${id}-size`}
            name={`${prefix}sizeGiB`}
            label="Size, in GiB"
            type="number"
            inputMode="numeric"
            min={1}
            max={65536}
            step={1}
            defaultValue={10}
            className="w-40"
            constraintMessage="Enter from 1 to 65536 GiB."
            {...field(`${prefix}sizeGiB`)}
          />
        </>
      ) : (
        <Picker
          id={`${id}-kept`}
          name={`${prefix}volumeId`}
          label="Volume"
          hint="Its data comes with it."
          {...field(`${prefix}volumeId`)}
        >
          {kept.map((v) => (
            <NativeSelectOption key={v.id} value={v.id}>
              {v.name}, {whereIs(v)}
            </NativeSelectOption>
          ))}
        </Picker>
      )}
    </div>
  )
}

/** A labelled select, with what the server said of what was picked. */
export function Picker({
  id,
  name,
  label,
  hint,
  defaultValue,
  value,
  onValue,
  serverError: error,
  onEdit,
  children,
}: {
  id: string
  name: string
  label: string
  hint: string
  defaultValue?: string
  // For what else depends on the pick
  value?: string
  onValue?: (value: string) => void
  serverError?: string
  onEdit?: (name: string) => void
  children: React.ReactNode
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription>
      <NativeSelect
        id={id}
        name={name}
        defaultValue={defaultValue}
        value={value}
        aria-describedby={error ? `${id}-hint ${id}-error` : `${id}-hint`}
        aria-invalid={error ? true : undefined}
        onChange={(e) => {
          onEdit?.(name)
          onValue?.(e.currentTarget.value)
        }}
        className={fieldSelect}
      >
        {children}
      </NativeSelect>
      <FieldErrorText id={`${id}-error`} className={error ? 'flex' : ''}>
        {error}
      </FieldErrorText>
    </Field>
  )
}
