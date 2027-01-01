import { queryOptions } from '@tanstack/react-query'
import { revealBucketConnection, type Service, type ServiceBucket } from '@/api/api.gen'
import { successData } from '@/api/fetch'
import { plural } from '@/lib/clusters'
import { formatBytes } from '@/lib/format'

// How to connect to a bucket, its key's secret included. It's kept only while it shows, and read again once what runs changes
export const bucketConnectionQuery = (s: Service) =>
  queryOptions({
    queryKey: ['bucket-connection', s.id, s.live?.id, s.domains[0]?.hostname],
    queryFn: async ({ signal }) => successData(await revealBucketConnection(s.id, { signal })),
    gcTime: 0,
  })

// What a bucket holds, as Velrod last read it, or why it isn't known
export function bucketHolds(s: Service, { usage }: ServiceBucket) {
  if (!usage) return s.live ? 'Not read yet' : 'Nothing yet'
  return usage.objects === 0 ? 'No files' : `${plural(usage.objects, 'file', 'files')}, ${formatBytes(usage.bytes)}`
}

// Where a bucket's settings have its key
export const keySection = { id: 'settings-key', title: 'Access key' }

// How clients of each language are made, with what they need beyond the variables Use in a service gives, which they read on
// their own: some look for a bucket at a hostname of its own, which leads nowhere, unless they're told not to
export const clients = [
  {
    language: 'Node.js',
    code: `import { S3Client } from '@aws-sdk/client-s3'

const s3 = new S3Client({ forcePathStyle: true })`,
  },
  {
    language: 'Python',
    code: `import boto3

s3 = boto3.client("s3")`,
  },
  {
    language: 'Go',
    code: `cfg, err := config.LoadDefaultConfig(ctx)
if err != nil {
	return err
}
client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })`,
  },
]
