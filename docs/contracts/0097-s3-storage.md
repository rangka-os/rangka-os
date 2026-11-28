# 0097: S3-compatible storage for attachments and backups

Status: proposed, built (28 Nov 2026; see "As built") · Owner: rangka-os (kernel, CLI) · Affects: operators (environment), backup (0005 §2),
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
| `RANGKA_S3_ADOPT` | `1` lets `serve` take over a prefix whose owner marker names another database (§6); unset it after that start |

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
- `files.bucket`, `files.endpoint`, `files.access_key`, `files.secret_key` are never read (no kernel ever read them).
  Next to `files.driver: s3` they stop the start, since that site believes they work; otherwise they are inert
  leftovers: `serve` and `backup` log a warning and `rangka validate` warns `files_key_unread`. A backup never fails
  on them.
- `RANGKA_FILES_DRIVER` wins over `files.driver: local`, as `RANGKA_FILES_DIR` wins over `files.path`.

### 2. The endpoint is trusted, but never the kernel's own services
Operator configuration is trusted more than a connector's: the connector egress policy (`RANGKA_CONNECTOR_EGRESS`,
0017 §5) does **not** apply, because the usual self-hosted and hosted setup is a MinIO on the same private network.
Two rules still apply, on every connection after DNS (the dialer's control hook, as the egress guard does):
- **Not the kernel's database**: every host and port of `DATABASE_URL` (fallback hosts included).
- **Not the kernel's own listen address** (`--addr`; an unspecified host means every local address on that port).
A misconfigured endpoint would otherwise send signed requests, with object bytes, to Postgres or loop back into the
kernel's own API. Both are refused with `s3: endpoint ... is the kernel's own ...` before a byte is sent.
- https only, unless `RANGKA_S3_ALLOW_HTTP=true`, and then only to a loopback or private address (checked on the
  connection).
- Every loopback address counts as one: a database on 127.0.0.1:5432 also refuses ::1:5432 and 127.0.0.2:5432. TLS verifies the system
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
  without downloading the whole object. A download follows its request's context, a body that sends nothing for a
  minute is aborted, and a read of the whole object from the start is hashed: a mismatch ends in an error instead
  of a clean end. A request with more than 5 ranges is served whole (one read instead of one per range).
- Uploads and deletes of one blob are ordered by a lock per (org, sha256), so one blob's S3 round trip never waits
  for another's.
- **Delete** is idempotent (a missing object is not an error).
- At start-up the kernel lists one key under the prefix: a wrong key pair, a missing bucket or a refused endpoint stops
  the start with the S3 error code; a network failure or a 5xx is logged and the kernel starts (attachments then
  fail with 500 until the store answers).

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
rangka files migrate --to s3|local --db <url> [--files-dir dir] [--org id] [--verify] [--delete-source] [--adopt-bucket]
```
- Copies every blob that an `rk_attachments` row points at (distinct org and sha256) from the other driver to the
  named one. The source for `--to s3` is the local files directory (resolved as `serve` does), and for `--to local`
  the S3 store.
- **Idempotent and resumable**: a blob already at the target with the right size is skipped (with `--verify`, it is
  read back and hashed). A run cut off midway is run again.
- **Checksums**: every copied blob is hashed while read and must equal its name; the S3 write also carries the hash
  (§3). A mismatch, or a source blob that is missing, is reported and the run exits non-zero after trying the rest.
- `--delete-source` removes a source blob only after its copy is verified, and only on a run with every `serve` of
  the database stopped. As a best-effort guard it refuses while another connection listens for the kernel's events;
  it does not see a request-only kernel (which never listens) or a `serve` connected as a role whose
  `pg_stat_activity` rows it may not read, so stopping them stays the operator's job.
- A run that writes the bucket (`--to s3`) or deletes from it (`--to local --delete-source`) first claims the prefix
  for this database (§6) and refuses one another database owns, unless `--adopt-bucket`. A plain `--to local` only
  reads, and claims nothing.
- The switch: run it while the old driver serves, stop the kernel, run it again (copies only what arrived since), set
  `RANGKA_FILES_DRIVER`, start.

### 6. Backups to S3
```
rangka backup --to s3 [--org id] [--keep N] [--keep-days D] [--part-mb 16]
rangka backup list [--org id]
rangka restore --s3 <archive name> --db <url> [--into dir] [--into-live-bucket]
```
- The archive (0005 §2, unchanged format) is streamed into a **multipart upload**: one part (16 MiB by default, 5 MiB
  at least) is in memory at a time, each part signed with its SHA-256. The object exists only after
  `CompleteMultipartUpload`; a failed backup aborts the upload, so no partial archive is ever listed. A small archive
  is one `PUT`.
- Names are `<backup prefix>rangka-<org>-<YYYYMMDD-HHMMSS>.tar.gz`, and `rangka-_all-<…>` for the whole database.
  `all` and ids starting with `_` are reserved: no new organisation may take them, so the scopes never share a name.
  (Local archive names are unchanged: `rangka-all-…`.)
- **Retention** after a successful upload: among archives of exactly the same scope (one org, or the whole database), an archive is
  deleted when it is not among the newest `--keep` and (when `--keep-days` is given) older than `--keep-days`. The
  archive just written is never deleted; other objects under the prefix are never touched. No flag: nothing deleted.
- `RANGKA_S3_SSE` applies to archives as to blobs.
- `restore --s3` downloads the archive to a temp file (0600, removed after) and restores it as a local archive.
- **Two databases never share one attachments prefix.** Object keys hold no database identity, and a kernel deletes
  a blob its own database no longer references. With the s3 driver, `restore` refuses a prefix that already holds
  objects unless `--into-live-bucket` says this database replaces the one that wrote it (the bucket survived, the
  database did not); a restored copy gets its own `RANGKA_S3_FILES_PREFIX`. `--files` is refused with the s3 driver.
  "Several kernels can share one bucket" means several kernels of one database.
- **The prefix names its owner** (review 18.14a N1). `<prefix>.rangka-owner` is a small JSON object
  `{"installation", "database", "claimed_at"}`. `installation` is the database's random id: 16 random bytes in hex,
  the one row of `rk_installation`, made on first use under an advisory lock. Only `installation` is compared;
  `database` (`current_database()`) and the time are for the reader.
  - **Not in any archive.** `backup` leaves `rk_installation` out of org and whole-database archives (listed in
    `excluded`), and `restore` never loads it, even from an archive written before it was left out. So a database
    restored from an archive is always another installation.
  - **Claim.** With no marker, the first write or delete writes one with `If-None-Match: *`, so of two databases
    claiming a new prefix at once exactly one wins; the loser reads the winner's marker and is refused. A marker
    that names this database: nothing to do. An install from before markers (blobs, no marker) is claimed the same
    way at its next start, so an upgrade keeps working.
  - **Refuse.** A marker that names another database, or that cannot be parsed, is refused with an error that names
    the marker, the other installation and the override:
    - `serve`: at start (`RANGKA_S3_ADOPT=1`). When the store does not answer at start, the kernel starts, and its
      first upload or delete claims the prefix or is refused.
    - `files migrate`: when it writes or deletes there (`--adopt-bucket`).
    - `restore`: any marker at all, since the target is a new database (`--into-live-bucket`). A new prefix is
      claimed for the restored database after its rows are loaded, which also settles two restores into one new
      prefix: the second stops there.
  - **Adopt.** The override rewrites the marker to name this database. From then on the replaced database's `serve`
    is refused at its next start, or at its first write if it was not yet claimed. A `serve` already running keeps
    its claim until restarted.
  - **Residuals.**
    - A copy made outside `rangka backup` (`pg_dump`, a disk or volume snapshot, a physical replica) carries
      `rk_installation` and passes for the original. Give it its own prefix before it starts.
    - A store that ignores `If-None-Match` (rather than refusing it with 501, which falls back to a plain write)
      lets two first claims at the very same moment both succeed: the later write wins the marker.
    - Before production has started once on this version, its prefix has no marker, and whichever database starts
      first claims it.
    - `RANGKA_S3_ADOPT=1` left set re-adopts on every start, so unset it.
    - Reads are never refused: a copy may still read (`--to local`, downloads) another database's prefix.
  - Rejected alternative: `pg_control_system().system_identifier` with the database oid. It needs `pg_monitor` or
    superuser on most hosts and may be withheld on managed Postgres. It changes on `pg_upgrade` (a new cluster), so
    production would refuse its own prefix after a major upgrade. A physical replica shares it as well.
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

### 8. Permissions the key pair needs
`s3:ListBucket` on the bucket (the start check, and so that a missing object answers 404, not 403), and
`s3:GetObject`, `s3:PutObject`, `s3:DeleteObject`, `s3:AbortMultipartUpload` on the prefix (the owner marker of §6
is an object under the prefix, read and written with the same permissions). With SSE-KMS also
`kms:GenerateDataKey` and `kms:Decrypt` on the key. A backup-only key pair (a separate backup bucket) needs no
`DeleteObject` when retention is off and the bucket's own lifecycle rules expire archives.

## Not in this contract
- Per-org buckets; presigned downloads; SSE-C; client-side encryption of archives; scheduled backups (still cron);
  lifecycle rules (set them on the bucket); moving blobs that no `rk_attachments` row points at.

## Consequences
- A kernel can run without a persistent disk for attachments, and several kernels of one database can share one
  bucket and prefix.
- The operator has one more set of credentials to rotate; rotating is a restart with new variables.

## As built (28 Nov 2026, branch feat/drivers-s3)
- **Packages.** `internal/s3` (config from the environment, SigV4 signer, client, own-address guard),
  `internal/s3/s3test` (the fake), `files.S3` and `files.Migrate`, `backup.S3Target`, `server.FilesDriver`, and the
  CLI commands of §5-6. No new module dependency (`go.mod` unchanged; `pgconn` from pgx parses the database URL).
- **Signing.** Header SigV4 with `x-amz-content-sha256` always the real payload hash (never `UNSIGNED-PAYLOAD`).
  Signed headers: host and every request header except Authorization, User-Agent, Content-Length,
  Accept-Encoding, Connection, Expect, Transfer-Encoding. `Accept-Encoding: identity` turns Go's transparent gzip off.
  `TestSignatureKnownAnswers` reproduces AWS's four published examples (GET object with Range, PUT with
  `x-amz-storage-class`, GET `?lifecycle`, GET `?max-keys=2&prefix=J`). The connector signer on
  `feat/connector-signing` (contract 0077) has its own `awsEncode`/`hmacSHA256`; merge them when both land.
- **Retries.** Network errors and 500/502/503/504 are retried twice (300 ms, 1.2 s) with the body re-read from the
  start (a temp file, or the part buffer); a refused own address and a cancelled context are not.
- **Transport.** No proxy from the environment (the guard must see the endpoint's address), redirects not followed,
  TLS 1.2+, response headers within 2 minutes, no overall timeout on a body (archives are large).
- **Guard** (`s3.NewGuard`): `DATABASE_URL` hosts and fallbacks resolved at start (a name that does not resolve is
  skipped), the listen address; an unspecified listen host covers loopback and every interface address on that
  port. `serve` passes `--addr`; the CLI passes `RANGKA_ADDR` (default `:8080`, serve's default). The check runs on
  the connection's remote address, so a name resolving to the database, or a rebinding, is refused too.
  `feat/connector-db-bus` (contract 0094) has `connectors.OwnAddresses` for the same pairs: one helper after merge.
- **Start-up** (`openFiles`): `system.rk` `files.bucket|endpoint|access_key|secret_key` set → error; `files.driver:
  s3` without `RANGKA_FILES_DRIVER=s3` → error; an unknown `RANGKA_FILES_DRIVER` → error; an `s3.Error` answer or an
  own address → error; any other failure of the check (network) → logged, the kernel starts. The secret and session
  token are registered with the log redactor also when read from `RANGKA_S3_SECRET_ACCESS_KEY_FILE`.
- **Status.** `/system/status` `capabilities.files.driver` is the store in use and `path` is `s3://<bucket>/<prefix>`.
- **Backups.** The pre-migrate backup (`RANGKA_ENV=production`) of a kernel on the s3 driver reads every blob from the
  bucket into the archive, as a manual backup does: correct, but slow for a large bucket. An archive name with `/`
  (an org id with a slash) is refused for `--to s3`.
- **`.env`.** `backup` skips files named `.env` or `.env.*` anywhere in the site tree (§1: the operator's secrets).
- **Cloudflare R2** encrypts every object itself: leave `RANGKA_S3_SSE` unset there.
- **Not built** besides "Not in this contract": deprecating the `system.rk` `files.bucket|endpoint|access_key|secret_key`
  keys in the schema (they stay valid in schema 0.5 and are refused at start; drop them in the next schema version);
  parallel copies in `files migrate` (one blob at a time).
- **Tests** (no network, no container): `internal/s3` (known answers, both addressing styles, paging, payload hash
  refused, bad key id / secret / region / bucket, multipart sizes around the part size with SSE-KMS headers, abort
  on a reader error, retries, the guard for database, fallback host, listen and unspecified listen addresses, config
  validation and masking); `internal/files` (s3 driver, dedupe, ranged reads, org isolation, bad key pair, migrate:
  cut-off run resumed, idempotent, `--verify` repairs a damaged copy, damaged source refused with no stray object,
  move back with `--delete-source`); `internal/backup` (round trip through the bucket with multipart and SSE, restore
  into another bucket and into a files dir, failures leave no archive or open upload, missing and damaged blobs,
  bad key pair, retention by count and age per scope, `.env` not archived); `internal/server` (upload, download,
  Range, SVG/HTML headers, a refused download never reads the bucket, delete removes the object, status, every
  start-up refusal); `cmd/rangka` (`files migrate` both ways and resumed, `backup --to s3 --keep`, `backup list`,
  `restore --s3`, flag conflicts).

### Fix round 1 (security review, 28 Nov 2026)
- M1: whole-database bucket archives are `rangka-_all-…`; retention and `backup list` match scopes exactly; org ids
  `all` and `_…` are refused for new organisations (`auth.ReservedOrgID`, in `EnsureOrg`, `EnsureOrgCode`,
  `SetOrgName`; an existing one keeps working). Rangka Cloud's slug reserved list should add `all` (follow-up there).
- M2: §6 "two databases never share one prefix"; `restore` checks the prefix before writing the database.
- L1-L9 and I1-I4, I6 as described in §1-§6 above. I5 (a retry may re-read a body the transport still holds) is kept:
  the signed payload hash refuses a corrupted retry.

### Fix round 2 (re-review, 28 Nov 2026)
- N1: the owner marker of §6 (`files.S3.Claim`, `store.InstallationID`, `s3.Client.PutIfAbsent`). `serve`, `files
  migrate` and `restore` refuse another database's prefix. The overrides are `RANGKA_S3_ADOPT=1`, `--adopt-bucket`
  and `--into-live-bucket`. `rk_installation` is in no archive. The s3test fake honours `If-None-Match: *` and can
  answer it with 501.
- L8: §5 calls the `--delete-source` guard best effort.
- N2-N6 and L7 (429 at the start check starts) landed before this round, as described in §1-§6.
