import type { DomainCertificate } from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { Button } from '@/components/ui/button'
import { downloadText } from '@/lib/logs'

const choices: Choice<DomainCertificate>[] = [
  {
    value: 'public',
    label: "Let's Encrypt",
    description: "For a domain on the internet. Every browser trusts it. Let's Encrypt has to reach the domain on port 80.",
  },
  {
    value: 'private',
    label: "The cluster's own authority",
    description: 'For a domain only your network reaches. Browsers warn about it until they trust the authority, whose certificate you can download.',
  },
]

/** Whose certificate a domain gets, as radio cards. */
export function CertificateChoice({ id, defaultValue }: { id: string; defaultValue: DomainCertificate }) {
  return <ChoiceGroup id={id} name="certificate" legend="Certificate from" choices={choices} defaultValue={defaultValue} />
}

/** What private certificates take: the authority that gives them, trusted by whoever visits, with its certificate to download. */
export function Authority({ clusterName, certificate }: { clusterName: string; certificate: string }) {
  return (
    <div className="flex flex-col items-start gap-2 text-sm">
      <p className="text-pretty text-muted-foreground">
        Browsers warn about certificates from {clusterName}'s own authority until the device trusts it. Download its certificate, and add it to the
        device's trusted authorities.
      </p>
      <Button size="sm" variant="outline" onClick={() => downloadText(`${clusterName}-authority.pem`, certificate)}>
        Download the authority's certificate
      </Button>
    </div>
  )
}
