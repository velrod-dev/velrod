import { useState } from 'react'
import { CheckboxField } from '@/components/form-field'
import { VolumeFields, type FormField } from '@/components/volume-fields'
import { nameList } from '@/lib/format'
import { newServiceVolume } from '@/lib/volumes'

/**
 * Whether a new service keeps its data in a volume, and which. Declared are the folders its image says it keeps data in: a
 * lone one is where the volume goes, unless someone decides otherwise. Of several, the pick is theirs, as the wrong one would
 * lose what's in the others.
 */
export function NewServiceVolume({
  projectId,
  declared,
  checked,
  onChange,
  field,
}: {
  projectId: string
  declared: string[]
  checked: boolean
  onChange: (checked: boolean) => void
  field: FormField
}) {
  const [path, setPath] = useState<string>()
  return (
    <div className="flex flex-col gap-4">
      <CheckboxField
        id="service-volume"
        name="volume"
        label="Keep its data in a volume"
        hint={
          declared.length > 0
            ? `The image keeps data in ${nameList(declared)}, which is lost with each deploy unless it's in a volume.`
            : 'For a service that writes files it needs later, such as a database. Without one, what it writes is lost with each deploy.'
        }
        checked={checked}
        onChange={onChange}
      />
      {checked ? (
        <div className="ms-7">
          <VolumeFields
            id="service-volume-0"
            prefix={newServiceVolume}
            projectId={projectId}
            path={path ?? (declared.length === 1 ? declared[0] : '')}
            onPath={setPath}
            pathHint={
              declared.length > 1
                ? `The image names ${nameList(declared)}. Pick the one with the data; another can have a volume of its own later.`
                : undefined
            }
            field={field}
          />
        </div>
      ) : null}
    </div>
  )
}
