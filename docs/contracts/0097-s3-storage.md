# 0097: S3-compatible storage for attachments and backups

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, CLI) · Affects: operators (environment), backup (0005 §2),
attachments (0011) · Builds on: 0005 (backup and restore), 0011 (attachments), 0017 (secrets, platform variables)

## Context
- Attachments live on the kernel's disk (0011 §1): `<root>/<orgdir>/<sha256[0:2]>/<sha256>`. A kernel on a container
  platform, or two kernels behind one load balancer, needs them somewhere else. `system.rk` has had
  `files.driver: s3` with `bucket`, `endpoint`, `access_key`, `secret_key` since 0.4, refused at start-up.
- Backups (0005 §2) are a `tar.gz` on the machine that runs `rangka backup`. Operators copy them off by hand and
  clear old ones by hand.
- Operators run AWS S3, MinIO, Cloudflare R2, Wasabi and the Indonesian clouds' object storage (IDCloudHost, Biznet
  Gio NEO). All speak the S3 API with SigV4; they differ in addressing (path or virtual host), region names
  (`auto` on R2) and TLS (self-signed MinIO on a private network).

## Decision

### 1. Where the configuration lives: the operator's environment, one per installation
The S3 settings are environment variables of the process (`.env`, a container's env, a secret mount), read by
`rangka serve` and the CLI. They are **not** per-org settings and **not** `system.rk` keys.

| Variable | Meaning |
| --- | --- |
| `RANGKA_FILES_DRIVER` | `local` (default) or `s3`: where attachments live |
| `RANGKA_S3_ENDPOINT` | `https://host[:port]`; default `https://s3.<region>.amazonaws.com` |
| `RANGKA_S3_REGION` | default `us-east-1` (`auto` for R2) |
| `RANGKA_S3_BUCKET` | the attachments bucket (required for the s3 files driver) |
| `RANGKA_S3_ACCESS_KEY_ID`, `RANGKA_S3_SECRET_ACCESS_KEY` | the key pair; `RANGKA_S3_SECRET_ACCESS_KEY_FILE` reads the secret from a file instead |
| `RANGKA_S3_SESSION_TOKEN` | temporary credentials only |
| `RANGKA_S3_ADDRESSING` | `auto` (default: virtual host on `*.amazonaws.com`, path elsewhere), `path` or `virtual` |
| `RANGKA_S3_FILES_PREFIX` | key prefix of attachments, default `files/` |
| `RANGKA_S3_BACKUP_BUCKET`, `RANGKA_S3_BACKUP_PREFIX` | backup archives; default the attachments bucket and `backups/` |
| `RANGKA_S3_SSE` | server-side encryption of every object written: `AES256` or `aws:kms` (`RANGKA_S3_SSE_KMS_KEY_ID` optional) |
| `RANGKA_S3_CA_FILE` | PEM certificates trusted besides the system roots (a private MinIO) |
| `RANGKA_S3_ALLOW_HTTP` | `true` lets the endpoint be `http://`; otherwise only https is accepted |

Why installation-wide and operator-owned:
- **One bucket holds every org's files.** Orgs never share blobs (0011 §1), but where bytes are stored, how much they
  cost and which country they sit in is the operator's decision, like the database URL.
- **Secrets stay out of the database and out of every archive.** The key pair is only in the process environment. It
  never reaches a table, so it is in no org or whole-database backup, and there is nothing to encrypt in the DB. The
  JSON log redacts `RANGKA_S3_SECRET_ACCESS_KEY` and `RANGKA_S3_SESSION_TOKEN`, errors carry only the S3 error code and
  message, and the configuration prints with the secret masked.
- **A company never points the kernel's storage.** On a hosted kernel the company controls `system.rk`; `RANGKA_*`
  is a platform prefix that `system.rk` may never read (0017 §2), so a company cannot redirect files, or read the
  operator's key pair, through it.
- Per-org buckets (an org bringing its own) are not built: they would put org-owned credentials in the database,
  in that org's archive, and make a backup's files depend on a credential the restore target may not hold.

`system.rk` keeps its keys for compatibility, with a narrower meaning:
- `files.driver: s3` states that the site expects S3: start-up fails unless `RANGKA_FILES_DRIVER=s3`.
- `files.bucket`, `files.endpoint`, `files.access_key`, `files.secret_key` are no longer read: start-up fails with a
  message naming the variables to set instead, so a site never silently stores locally while its owner believes
  otherwise.
- `RANGKA_FILES_DRIVER` wins over `files.driver: local`, as `RANGKA_FILES_DIR` wins over `files.path`.

### 2. The endpoint is trusted, but never the kernel's own services
Operator configuration is trusted more than a connector's: the connector egress policy (`RANGKA_CONNECTOR_EGRESS`,
0017 §5) does **not** apply, because the usual self-hosted and hosted setup is a MinIO on the same private network.
Two rules still apply, on every connection after DNS (the dialer's control hook, as the egress guard does):
- **Not the kernel's database**: every host and port of `DATABASE_URL` (fallback hosts included).
- **Not the kernel's own listen address** (`--addr`; an unspecified host means every local address on that port).
A misconfigured endpoint would otherwise send signed requests, with object bytes, to Postgres or loop back into the
kernel's own API. Both are refused with `s3: endpoint ... is the kernel's own ...` before a byte is sent.
- https only, unless `RANGKA_S3_ALLOW_HTTP=true` (a MinIO on loopback in development). TLS verifies the system
  roots plus `RANGKA_S3_CA_FILE`; there is no "skip verify".
- Redirects are not followed (S3 answers a wrong region with 301 and an error body, which is reported).

### 3. Attachment storage
- `files.Store` gains `Stat` (size, or `os.ErrNotExist`) and `Driver`. `Local` is unchanged on disk.
- The s3 driver uses the same layout under the prefix: `<prefix><orgdir>/<sha[0:2]>/<sha>` (0011 §1).
- **Put** streams the upload to a temp file (0600) while hashing, then sends it with
  `x-amz-content-sha256: <hex sha256>`: the payload hash is part of the signature, so the server verifies the bytes it
  stored are the bytes hashed. A blob already there with the same size is not sent again (content addressing). Each
  object is written with `Content-Type: application/octet-stream` and `Content-Disposition: attachment`, so the bucket
  itself would never render one inline even if someone made it public.
- **Open** asks for the size (HEAD) and then reads with ranged GETs, so `Range` requests from the browser are served
  without downloading the whole object.
- **Delete** is idempotent (a missing object is not an error).
- At start-up the kernel lists one key under the prefix: a wrong key pair, a missing bucket or a refused endpoint stops
  the start with the S3 error code; a network timeout is logged and the kernel starts (attachments then fail with 500
  until the store answers).

### 4. Downloads go through the kernel
`GET /api/v1/attachments/{id}` keeps its permission checks (0011 §4-5) and streams the bytes through the kernel. No
presigned URLs:
- the response headers that make a download safe (`Content-Type` from the sniffed type, `X-Content-Type-Options:
  nosniff`, `Content-Security-Policy: sandbox`, `Content-Disposition: attachment` for everything but raster images
  and PDF) stay the kernel's, so an uploaded HTML or SVG never runs on any origin;
- a presigned URL is a bearer token: it outlives a revoked permission for its lifetime and leaks through history,
  logs and `Referer`;
- the bucket may be on a private network the browser cannot reach.
The cost is the kernel's bandwidth; a presigned mode can be added later behind the same check if a deployment needs it.

### 5. Moving files: `rangka files migrate`
```
rangka files migrate --to s3|local --db <url> [--files-dir dir] [--org id] [--verify] [--delete-source]
```
- Copies every blob that an `rk_attachments` row points at (distinct org and sha256) from the other driver to the
  named one. The source for `--to s3` is the local files directory (resolved as `serve` does), and for `--to local`
  the S3 store.
- **Idempotent and resumable**: a blob already at the target with the right size is skipped (with `--verify`, it is
  read back and hashed). A run cut off midway is run again.
- **Checksums**: every copied blob is hashed while read and must equal its name; the S3 write also carries the hash
  (§3). A mismatch, or a source blob that is missing, is reported and the run exits non-zero after trying the rest.
- `--delete-source` removes a source blob only after its copy is verified.
- The switch: run it while the old driver serves, stop the kernel, run it again (copies only what arrived since), set
  `RANGKA_FILES_DRIVER`, start.

### 6. Backups to S3
```
rangka backup --to s3 [--org id] [--keep N] [--keep-days D] [--part-mb 16]
rangka backup list [--org id]
rangka restore --s3 <archive name> --db <url> [--into dir]
```
- The archive (0005 §2, unchanged format) is streamed into a **multipart upload**: one part (16 MiB by default, 5 MiB
  at least) is in memory at a time, each part signed with its SHA-256. The object exists only after
  `CompleteMultipartUpload`; a failed backup aborts the upload, so no partial archive is ever listed. A small archive
  is one `PUT`.
- Names are `<backup prefix>rangka-<org|all>-<YYYYMMDD-HHMMSS>.tar.gz`, as on disk.
- **Retention** after a successful upload: among archives of the same scope (the same org, or `all`), an archive is
  deleted when it is not among the newest `--keep` and (when `--keep-days` is given) older than `--keep-days`. The
  archive just written is never deleted; other objects under the prefix are never touched. No flag: nothing deleted.
- `RANGKA_S3_SSE` applies to archives as to blobs.
- `restore --s3` downloads the archive to a temp file (0600, removed after) and restores it as a local archive.
- With the s3 files driver, `backup` reads blobs from the bucket (each hashed while archived and compared with its
  name) and `restore` writes them into the bucket; the archive format does not change, so an archive moves between
  drivers.
- Archive contents are not encrypted by the kernel (unchanged); use SSE, a bucket policy, and a separate backup
  bucket with object lock for ransomware protection.

### 7. Implementation
- A small SigV4 S3 client in `internal/s3` (header signing, single PUT, multipart, ranged GET, HEAD, DELETE,
  ListObjectsV2), no new dependency. Known-answer tests use AWS's published signing examples.
- `internal/s3/s3test` is an in-process S3 server that checks signatures and payload hashes, used by the tests of
  files, backup, api and the CLI; no network or container is needed.

## Not in this contract
- Per-org buckets; presigned downloads; SSE-C; client-side encryption of archives; scheduled backups (still cron);
  lifecycle rules (set them on the bucket); moving blobs that no `rk_attachments` row points at.

## Consequences
- A kernel can run without a persistent disk for attachments, and several kernels can share one bucket.
- The operator has one more set of credentials to rotate; rotating is a restart with new variables.
