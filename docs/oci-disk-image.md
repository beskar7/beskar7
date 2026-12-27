# OCI disk image format

How a raw disk image is stored in an OCI registry so that a host can be installed from it with an `oci://`
`targetImageURL`, which Beskar7 takes *from v0.18.0*. The format is not specific to Beskar7: any tool can write it, and any tool can read it. What the
inspector does with such an image is in the [inspector contract §8.3](inspector-contract.md#83-oci-image-source-v53),
and how to publish one is in [Building a target image](building-images.md#publish-to-an-oci-registry).

## The manifest

The image is one OCI image manifest (`application/vnd.oci.image.manifest.v1+json`), not an image index. Its layers are
uncompressed ranges of the disk, called chunks.

| Part | Name |
|---|---|
| `artifactType` | `application/vnd.rawdisk.image.v1` |
| config media type | `application/vnd.rawdisk.config.v1+json` |
| layer media type | `application/vnd.rawdisk.chunk.v1` |
| layer annotation | `rawdisk.chunk.offset` |

`rawdisk.chunk.offset` is deliberately not a reverse-domain key, which the OCI image spec recommends for annotations. It
matches the media types, and a real domain would tie the format to one project.

```json
{
  "schemaVersion": 2,
  "mediaType": "application/vnd.oci.image.manifest.v1+json",
  "artifactType": "application/vnd.rawdisk.image.v1",
  "config": {
    "mediaType": "application/vnd.rawdisk.config.v1+json",
    "digest": "sha256:<config-digest>",
    "size": 61
  },
  "layers": [
    {
      "mediaType": "application/vnd.rawdisk.chunk.v1",
      "digest": "sha256:<chunk-digest>",
      "size": 67108864,
      "annotations": { "rawdisk.chunk.offset": "0" }
    },
    {
      "mediaType": "application/vnd.rawdisk.chunk.v1",
      "digest": "sha256:<chunk-digest>",
      "size": 67108864,
      "annotations": { "rawdisk.chunk.offset": "1073741824" }
    }
  ]
}
```

## The config

| Field | Required | Meaning |
|---|---|---|
| `totalSize` | yes | Size of the disk image in bytes. Above zero and a multiple of 512. |
| `format` | yes | `raw`, the only format. |
| `chunkSize` | no | Chunk size the writer used, in bytes. Informational. |
| `osType` | no | Operating system on the disk. Informational. |

## Chunks

- `rawdisk.chunk.offset` is the byte offset of the chunk on the disk, as a decimal string of digits only. It is a
  multiple of 512.
- The offset alone places a chunk. The order of the layers has no meaning.
- Chunks do not overlap, and none ends past `totalSize`. They can differ in size.
- A range that no chunk covers reads as zeros. A writer leaves out all-zero chunks, and a reader must make those ranges
  read as zeros, since the disk can hold old data.
- An all-zero disk has a config and only the `application/vnd.oci.empty.v1+json` placeholder layer, which carries no data.

## One-layer images

An image can also be a single layer that holds the whole disk, which a plain `oras push` can write:

```bash
oras push --artifact-type application/vnd.rawdisk.image.v1 \
  <registry>/vm-images:v1 disk.raw:application/vnd.rawdisk.chunk.v1
```

- A chunk without an offset starts at 0, but only when it is the only chunk. With several chunks, a missing offset is an
  error.
- The config can be the empty one (`application/vnd.oci.empty.v1+json`, which `oras` writes by default) only when there
  is exactly one chunk and it is at offset 0. The size of that layer is then the disk size, so it is a multiple of 512.
- Both media types are required. A push without them is refused.

It costs more than chunks:

- The host downloads the zeros too, so the download is as large as the disk image.
- A download that breaks starts again from byte 0. The whole deployment has to finish within the manager's
  `--deployment-timeout`, 20 minutes by default, or the machine fails with `DeploymentTimedOut`. A 10 GB layer needs
  about 70 Mbit/s for that without a retry, so raise the flag for large images or slow links. Keep it together with
  `--inspection-timeout` (10 minutes by default) under 60 minutes, the lifetime of the host's token: with an expired
  token the inspector cannot report that the deployment is done.
- Registries limit the size of a layer. On ghcr.io it is 10 GB.

## KubeSwift names

`swiftctl image publish` from [KubeSwift](https://github.com/kubeswift-io/kubeswift) writes the same chunked format under
its own names. They are accepted as aliases:

| Neutral name | KubeSwift name |
|---|---|
| `application/vnd.rawdisk.image.v1` | `application/vnd.kubeswift.vmimage.v1` |
| `application/vnd.rawdisk.config.v1+json` | `application/vnd.kubeswift.vmimage.config.v1+json` |
| `application/vnd.rawdisk.chunk.v1` | `application/vnd.kubeswift.vmdisk.chunk.v1` |
| `rawdisk.chunk.offset` | `kubeswift.io/chunk-offset` |

- A manifest uses one set of names. A reader refuses a mix, because a reader that skips layers it does not know would
  lose data.
- The one-layer rules apply to the neutral names only. With KubeSwift's names the config and every offset are required.
