-- Kernel tables (layer 1). Idempotent: run by every `rangka migrate`.
create table if not exists rk_meta_files (
  path       text primary key,          -- change-set path: apps/crm/models/deal.rk, system.rk, themes/x.rk
  kind       text not null default '',
  hash       text not null,             -- sha256 of the file text
  applied_at timestamptz not null default now()
);
create table if not exists rk_migrations (
  id         bigserial primary key,
  at         timestamptz not null default now(),
  source     text not null default 'migrate',
  statements text[] not null
);
create table if not exists rk_orgs (
  id         text primary key,
  name       text not null,
  created_at timestamptz not null default now()
);
create table if not exists rk_users (
  id            bigserial primary key,
  email         text not null unique,
  full_name     text not null default '',
  password_hash text,
  created_at    timestamptz not null default now()
);
create table if not exists rk_members (
  org_id  text not null references rk_orgs(id) on delete cascade,
  user_id bigint not null references rk_users(id) on delete cascade,
  role    text not null,                -- owner, sales_manager, sales_rep, …
  record  text,                         -- the user record (core user model) this member is, e.g. USR-001
  primary key (org_id, user_id)
);
alter table rk_orgs add column if not exists code text not null default '';
alter table rk_members add column if not exists outlets text[] not null default '{}';
alter table rk_users add column if not exists signed_in_at timestamptz;   -- first sign-in (contract 0056 §2: pending until set)
-- when the member last used the organisation (contract 0055 §1), written at most every 5 minutes
alter table rk_members add column if not exists last_active_at timestamptz;
create table if not exists rk_identities (
  issuer     text not null,                -- upstream OIDC issuer URL
  subject    text not null,                -- the issuer's stable user id (sub)
  user_id    bigint not null references rk_users(id) on delete cascade,
  created_at timestamptz not null default now(),
  primary key (issuer, subject)
);
create index if not exists rk_identities_user on rk_identities (user_id);
create table if not exists rk_upstream_states (   -- upstream sign-in in flight (contract 0042 §3): 10 minutes, one use
  state_hash text primary key,              -- sha256 of state; the browser holds the value
  upstream   text not null,                 -- auth.upstream id the flow was started for
  browser_hash text not null,               -- sha256 of the rk_upstream cookie set at start (binds the flow to that browser)
  nonce_hash text not null,                 -- sha256 of nonce; compared with the id_token's nonce
  verifier   text not null,                 -- PKCE code_verifier, sent to the token endpoint, so kept as is
  to_path    text not null,                 -- same-site path to land on
  expires_at timestamptz not null
);
create table if not exists rk_sessions (
  id         text primary key,          -- sha256 of the cookie value
  user_id    bigint not null references rk_users(id) on delete cascade,
  org_id     text not null,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null
);
-- how the session was opened: password or upstream (contract 0042 §6 applies auth.password when it switches org)
alter table rk_sessions add column if not exists method text not null default 'password';
-- a system session (contract 0055 §2): works like any session, but nothing it does counts as activity
alter table rk_sessions add column if not exists system boolean not null default false;
create table if not exists rk_tokens (
  id           bigserial primary key,
  user_id      bigint not null references rk_users(id) on delete cascade,
  org_id       text not null,
  name         text not null default '',
  token_hash   text not null unique,
  created_at   timestamptz not null default now(),
  last_used_at timestamptz,
  expires_at   timestamptz
);
alter table rk_tokens add column if not exists scopes text[] not null default '{}'; -- secrets:write (contract 0017 §3)
-- contract 0106: integration keys. A key's holder is a service member (no password, never signs in); the token counts
-- its requests per day for the owner's list.
alter table rk_users add column if not exists service boolean not null default false;
alter table rk_tokens add column if not exists req_day date;
alter table rk_tokens add column if not exists req_count bigint not null default 0;
-- contract 0056 §5 upgrade: an account with a session or an API token it created has signed in before signed_in_at
-- existed, so it is not pending. A password or an identity link is no proof (invitees get both). Runs on every start;
-- it only fills nulls, and openSession sets the column from then on.
update rk_users u set signed_in_at = f.first
  from (select user_id, min(at) as first from (
          select user_id, created_at as at from rk_sessions where not system
          union all select user_id, created_at from rk_tokens) a group by user_id) f
  where u.id = f.user_id and u.signed_in_at is null;
-- sign-in links of Pengaturan → Tim (contract 0056 §4): shown once to the owner, 72 hours, one use; the person sets a
-- password with it. Only the sha256 of the token is kept.
create table if not exists rk_signin_links (
  token_hash text primary key,
  user_id    bigint not null references rk_users(id) on delete cascade,
  org_id     text not null,
  created_by text not null,                 -- the owner's e-mail
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  used_at    timestamptz
);
create index if not exists rk_signin_links_user on rk_signin_links (user_id, org_id);
create table if not exists rk_keys (
  kid         text primary key,
  alg         text not null,
  private_pem text not null,
  created_at  timestamptz not null default now()
);
-- one row: this installation's random id. MQTT client ids carry it, so they differ between installations (contract
-- 0094 §2.1). It is in no archive (backup leaves it out, restore never loads it), so a restored copy is another
-- installation: the S3 attachments prefix names its owner by it (contract 0097 §6)
create table if not exists rk_installation (
  id         text primary key,
  created_at timestamptz not null default now()
);
-- contract 0160: the installation's tenant isolation mode (one row, recorded by the first migration) and the
-- organisations whose catalogue rows live in their own schema or database
create table if not exists rk_isolation (
  id        boolean primary key default true check (id),
  mode      text not null check (mode in ('shared', 'schema', 'database')),
  origin    text not null check (origin in ('first_boot', 'existing', 'move')),
  chosen_at timestamptz not null default now()
);
create table if not exists rk_isolation_orgs (
  org_id         text primary key,
  mode           text not null,
  location       text not null,
  provisioned_at timestamptz not null default now()
);
-- contract 0162 §2: in database mode a unit of work reads an organisation's records under the snapshot of its first
-- read (postgres_fdw), so a find-or-create behind an advisory lock checks, once it holds the lock, that the lock's
-- last holder committed before the unit of work started; else 40001 and the engine runs it again. One row per lock
-- (the hash of its mark): the last holder's transaction id. Written only in database mode; pruned after a day.
create table if not exists rk_lock_marks (
  k   bigint primary key,
  xid xid8 not null,
  at  timestamptz not null default now()
);
create or replace function rk_lock_fresh(mark text, snap text) returns void language plpgsql as $$
declare
  h bigint := hashtextextended(mark, 162);
  prev xid8;
  me xid8 := pg_current_xact_id();
begin
  select xid into prev from rk_lock_marks where k = h;
  if prev is not null and prev <> me and not pg_visible_in_snapshot(prev, snap::pg_snapshot) then
    raise exception 'rk_lock_fresh: % was released after this unit of work started', mark using errcode = '40001';
  end if;
  insert into rk_lock_marks (k, xid, at) values (h, me, now()) on conflict (k) do update set xid = excluded.xid, at = excluded.at;
end $$;
create table if not exists rk_oauth_codes (
  code_hash    text primary key,
  client_id    text not null,
  user_id      bigint not null,
  org_id       text not null,
  redirect_uri text not null,
  scope        text not null default '',
  nonce        text not null default '',
  challenge    text not null,
  expires_at   timestamptz not null
);
create table if not exists rk_naming (
  org_id text not null,
  prefix text not null,
  last   bigint not null,
  primary key (org_id, prefix)
);
create table if not exists rk_number_series (
  org_id text not null,
  series text not null,
  period text not null,                 -- '' (never), 2026 (yearly), 2026-11 (monthly)
  last   bigint not null,
  primary key (org_id, series, period)
);
create table if not exists rk_audit (
  id      bigserial primary key,
  at      timestamptz not null default now(),
  org_id  text not null default '',
  actor   text not null default '',
  kind    text not null,                -- record.created, changeset.applied, auth.login, …
  target  text not null default '',
  summary text not null default '',
  data    jsonb
);
create index if not exists rk_audit_org_at_idx on rk_audit (org_id, at desc);
-- the access log's 5-minute check (contract 0123 §2): one actor's recent entries on one target
create index if not exists rk_audit_access_idx on rk_audit (org_id, actor, target, at desc) where kind like 'access.%';
create table if not exists rk_jobs (
  id           bigserial primary key,
  kind         text not null,           -- action, flow
  args         jsonb not null default '{}',
  state        text not null default 'available', -- available, running, retryable, completed, discarded, cancelled
  queue        text not null default 'default',
  attempt      int not null default 0,
  max_attempts int not null default 3,
  errors       jsonb not null default '[]',
  result       jsonb,
  unique_key   text,
  org_id       text not null default '',
  created_at   timestamptz not null default now(),
  scheduled_at timestamptz not null default now(),
  attempted_at timestamptz,
  finalized_at timestamptz
);
create index if not exists rk_jobs_fetch_idx on rk_jobs (state, scheduled_at) where state in ('available', 'retryable');
create unique index if not exists rk_jobs_unique_idx on rk_jobs (unique_key) where unique_key is not null;
-- connector health (contract 0080 §5): every health query names the org, the connector and a kind, and is bounded by
-- a time window or limit 1
create index if not exists rk_audit_connector_idx on rk_audit (org_id, target, kind, at desc) where target like 'connector/%';
create index if not exists rk_jobs_connector_idx on rk_jobs (org_id, (args->>'connector'), state, created_at desc) where kind in ('call', 'poll');
create table if not exists rk_changesets (
  id         text primary key,
  org_id     text not null default '',
  title      text not null,
  reason     text not null default '',
  author     jsonb not null,
  ops        jsonb not null,
  layers     jsonb not null default '[]',
  risk       text not null default 'low',
  status     text not null,
  validation jsonb,
  preview    jsonb,
  history    jsonb not null default '[]',
  previous   jsonb,                     -- file versions before apply (for revert)
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
alter table rk_changesets add column if not exists source text not null default ''; -- 'ai' = proposed by the embedded assistant
alter table rk_changesets add column if not exists applied jsonb; -- path -> hash of the text apply wrote ('' = deleted); revert refuses when the file changed since
alter table rk_migrations add column if not exists steps jsonb, add column if not exists risk text, add column if not exists rolled_back_at timestamptz;
create table if not exists rk_attachments (
  id           text primary key,
  org_id       text not null,
  model        text not null,
  record       text not null,
  filename     text not null,
  content_type text not null,
  size         bigint not null,
  sha256       text not null,
  created_by   text not null default '',
  created_at   timestamptz not null default now()
);
create index if not exists rk_attachments_record_idx on rk_attachments (org_id, model, record);
create index if not exists rk_attachments_blob_idx on rk_attachments (org_id, sha256);
-- Row-level security on model tables (contract 0010 §4): with rangka.org set (per pooled connection), rows of
-- other orgs are invisible and cannot be written; with it empty (migrations, seed, scheduler scans) all pass.
create or replace function rk_org_ok(o text) returns boolean language sql stable as $$ select coalesce(nullif(current_setting('rangka.org', true), ''), o) = o $$;

create table if not exists rk_imports (
  id text primary key, org_id text not null, import text not null, scope text not null default '',
  file_name text not null default '', file_sha text not null, status text not null default 'previewed',
  rows integer not null default 0, skipped integer not null default 0,
  errors jsonb not null default '[]', preview jsonb not null default '[]', plan jsonb not null default '[]',
  records jsonb not null default '[]', created_by text not null default '', created_at timestamptz not null default now(),
  committed_at timestamptz);
-- contract 0132: what a preview found per record (mode, counts, changes, link targets to create, unresolved values, the
-- person's value mapping) and the link targets the commit creates
alter table rk_imports add column if not exists review jsonb not null default '{}';
alter table rk_imports add column if not exists targets jsonb not null default '[]';
create index if not exists rk_imports_org on rk_imports (org_id, import, created_at desc);
create unique index if not exists rk_imports_committed_file on rk_imports (org_id, import, scope, file_sha) where status = 'committed';
create table if not exists rk_import_keys (
  org_id text not null, import text not null, scope text not null, key_hash text not null, import_id text not null,
  primary key (org_id, import, scope, key_hash));

create table if not exists rk_approvals (
  id           text primary key,           -- apr_<random>
  org_id       text not null,
  model        text not null default '',   -- '' for flow approvals
  name         text not null default '',   -- record name at request time
  verb         text not null,              -- submit, cancel, <action>, or flow:<flow>
  policy       text not null,              -- approvals[].name, or the flow step label
  label        jsonb,
  approvers    text[] not null,
  state        text not null,              -- pending, approved, rejected, void
  snapshot     text not null,              -- sha256 hex
  args         jsonb not null default '{}', -- {force} / action args / flow resume state
  requested_by text not null,
  requester    jsonb not null,             -- {id, user, roles, human, system} the verb runs as
  requested_at timestamptz not null default now(),
  decided_by   text,
  decided_at   timestamptz,
  reason       text not null default '',
  used_at      timestamptz                 -- set when the verb ran with this approval (single-use)
);
create index if not exists rk_approvals_org_state_idx on rk_approvals (org_id, state, requested_at desc);
create index if not exists rk_approvals_record_idx on rk_approvals (org_id, model, name);

-- plan limits (contract 0028): the tenant's plan as an operator set it, and AI credits used per month
alter table rk_members add column if not exists added_at timestamptz not null default now();
create table if not exists rk_site_plan (
  id         int primary key default 1 check (id = 1),
  plan       text not null,                -- a plan name of features.rk
  source     text not null,                -- operator (rangka plan set) or config (config.rk plan, synced at serve)
  limits     jsonb not null default '{}',  -- the plan's limits when last synced (rangka user add reads them)
  changed_at timestamptz not null default now(),
  changed_by text not null default '',
  note       text not null default ''
);
-- operator grants and caps on the plan's limits (contract 0057 §2)
alter table rk_site_plan add column if not exists grants jsonb not null default '[]';
alter table rk_site_plan add column if not exists caps jsonb not null default '{}';
create table if not exists rk_plan_changes (
  id         bigserial primary key,
  from_plan  text not null,
  to_plan    text not null,
  changed_at timestamptz not null default now(),
  changed_by text not null default '',
  note       text not null default ''
);
-- PDF renders per month, and per hour past the plan's pdf_month limit (contract 0057 §1)
create table if not exists rk_pdf_usage (
  period    text primary key,              -- YYYY-MM in the site timezone
  used      bigint not null default 0,
  hour      text not null default '',      -- YYYY-MM-DDTHH of the slowed hour
  hour_used bigint not null default 0
);
create table if not exists rk_ai_usage (
  period text primary key,                 -- YYYY-MM in the site timezone
  used   bigint not null default 0
);

-- idempotent writes (contract 0030 §6): one row per (org, actor, Idempotency-Key). pending while the request runs,
-- committed in the engine transaction that wrote (target = the first record it wrote), done with the stored answer.
create table if not exists rk_idempotency (
  org_id       text not null,
  actor        text not null,
  key          text not null,
  request_hash text not null,               -- sha256 hex of method, path and body (without _occurred_at)
  claim        text not null default '',    -- random token of the request that holds the key
  state        text not null,               -- pending, committed, done
  target       text not null default '',    -- <model>/<name> written by the request
  status       integer not null default 0,
  response     jsonb,
  created_at   timestamptz not null default now(),
  primary key (org_id, actor, key)
);
create index if not exists rk_idempotency_created on rk_idempotency (created_at);
alter table rk_idempotency add column if not exists claim text not null default '';

-- connector secrets, db driver (contract 0017 §2): per-org data keys wrapped by the key-encryption key (KEK), which
-- never sits in the database, and AES-256-GCM values bound to org|connector|field|version. No plaintext anywhere.
create table if not exists rk_org_keys (
  org_id     text not null,
  dek_id     text not null,
  wrapped    bytea not null,              -- the data key sealed with the KEK
  nonce      bytea not null,
  kek_id     text not null,               -- which KEK wraps it (rangka secrets rewrap changes it)
  created_at timestamptz not null default now(),
  primary key (org_id, dek_id)
);
create table if not exists rk_secrets (
  org_id     text not null,
  connector  text not null,
  field      text not null,
  version    integer not null,
  ciphertext bytea not null,
  nonce      bytea not null,
  dek_id     text not null,
  hint       text not null default '',    -- last 4 characters, only for values of 16 characters or more
  set_by     text not null default '',
  set_at     timestamptz not null default now(),
  retire_at  timestamptz,                 -- set when a newer version replaces it (inbound grace period, §8)
  primary key (org_id, connector, field, version)
);
-- the account a secret was entered for: its connector's account fields when it was set (contract 0082 §5); the kernel
-- sends it only while they still hold those values
alter table rk_secrets add column if not exists account text not null default '';

-- inbound connector events already seen (contract 0002 §A.1, 0017 §7): a vendor retry or a replayed webhook with the
-- same event creates nothing. Rows older than 30 days are pruned by rangka serve.
create table if not exists rk_hook_events (
  org_id    text not null,
  connector text not null,
  trigger   text not null,
  key       text not null,
  at        timestamptz not null default now(),
  primary key (org_id, connector, trigger, key)
);
create index if not exists rk_hook_events_at on rk_hook_events (at);
-- webhook values a genuine delivery uses once (contract 0086 §4, verify.signature.replay): the hash of the value and
-- of the raw body, per org and connector (not per trigger: a token is spent once across the connector's triggers).
-- The same value with the same body is a vendor retry; with another body it is refused. Rows older than 48 hours
-- (twice the longest max_age) are pruned.
create table if not exists rk_hook_replays (
  org_id     text not null,
  connector  text not null,
  value_hash text not null,
  body_hash  text not null,
  at         timestamptz not null default now(),
  primary key (org_id, connector, value_hash)
);
create index if not exists rk_hook_replays_at on rk_hook_replays (at);
-- flows with idempotency: (contract 0002 §A.2): one row per (org, flow, key) a run of the flow committed. A later
-- run with the same key is skipped. The row is written in the flow's transaction, so a failed run frees the key.
create table if not exists rk_flow_keys (
  org_id text not null,
  flow   text not null,
  key    text not null,
  at     timestamptz not null default now(),
  primary key (org_id, flow, key)
);
-- the documents the run that holds the key created (<model>/<name>): once none is alive (deleted, or cancelled for
-- a submittable model) the key is free again, so a callback recorded after its draft was deleted records again
alter table rk_flow_keys add column if not exists docs text[] not null default '{}';
-- date flows (contract 0116 §3, §11): a flow on <model>.date runs once per record per day. The run's transaction
-- claims the row first, so a second tick, a retried job or a second instance skips the record; a failed run rolls its
-- claim back. A sweep deletes its flow's claims older than 7 days.
create table if not exists rk_flow_date_runs (
  org_id text not null,
  flow   text not null,
  model  text not null,
  record text not null,
  day    date not null,
  at     timestamptz not null default now(),
  primary key (org_id, flow, record, day)
);
alter table rk_flow_date_runs enable row level security;
alter table rk_flow_date_runs force row level security;
drop policy if exists rk_org on rk_flow_date_runs;
create policy rk_org on rk_flow_date_runs using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- poll triggers (contract 0002 §A.1): where the last poll stopped, per org, connector and trigger
create table if not exists rk_poll_cursors (
  org_id     text not null,
  connector  text not null,
  trigger    text not null,
  cursor     text not null,
  updated_at timestamptz not null default now(),
  primary key (org_id, connector, trigger)
);
-- ruang coba (contract 0052): at most one sandbox org per site, seeded with demo data and deleted whole
alter table rk_orgs add column if not exists sandbox boolean not null default false;
create unique index if not exists rk_orgs_one_sandbox on rk_orgs (sandbox) where sandbox;
create table if not exists rk_sandboxes (
  org_id       text primary key references rk_orgs(id) on delete cascade,
  real_org     text not null,                -- the org the sandbox belongs to (audit entries go there)
  fixtures     jsonb not null default '{}',  -- what create seeded, so reset can seed it again
  created_at   timestamptz not null default now(),
  last_used_at timestamptz not null default now()
);
-- paired devices (contract 0058 §2, 0048 §5, 0006 §2): browsers (rk_device cookie) and rangka-edge (rke_ token) of
-- one outlet. code is K1, K2, … per outlet in pairing order and never reused after revoke. Only the sha256 of the
-- secret is kept.
create table if not exists rk_devices (
  id           text primary key,             -- dev_ + 20 hex
  org_id       text not null,
  outlet       text not null,
  code         text not null,
  name         text not null default '',
  kind         text not null,                -- browser | edge
  token_hash   text not null unique,
  created_by   text not null default '',
  created_at   timestamptz not null default now(),
  last_seen_at timestamptz,
  revoked_at   timestamptz
);
create unique index if not exists rk_devices_code on rk_devices (org_id, outlet, code);
-- the last heartbeat of the device (contract 0058 §11): version, queue, last push and pull, shift open, printers
alter table rk_devices add column if not exists status jsonb;
alter table rk_devices add column if not exists status_at timestamptz;
-- rangka-edge self-update per outlet (contract 0138 §2): the owner rolls releases out (version '') or holds the outlet at
-- one version; manifest_url '' leaves the Edge's own source (update.json, the release build's default)
create table if not exists rk_edge_updates (
  org_id       text not null,
  outlet       text not null,
  manifest_url text not null default '',
  version      text not null default '',
  updated_by   text not null default '',
  updated_at   timestamptz not null default now(),
  primary key (org_id, outlet)
);
-- pairing codes: 8 characters, single use, 15 minutes; stored as sha256
create table if not exists rk_device_codes (
  code_hash  text primary key,
  org_id     text not null,
  outlet     text not null,
  created_by text not null default '',
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  used_at    timestamptz
);
-- cashier PIN (contract 0058 §2, 0048 §5): per membership, the kernel's password hash; pin_fails counts wrong PINs in a
-- row (5 lock it for 15 minutes on every device, 10 clear it)
alter table rk_members add column if not exists pin_hash text;
alter table rk_members add column if not exists pin_fails int not null default 0;
alter table rk_members add column if not exists pin_locked_until timestamptz;
-- a PIN session (method pin) is opened on one paired device; revoking the device ends it
alter table rk_sessions add column if not exists device_id text;
create index if not exists rk_sessions_device on rk_sessions (device_id) where device_id is not null;
-- wrong PINs per device: 20 in 15 minutes stop that device's unlocks
-- (a row is taken before the PIN is compared and dropped when it was right, so parallel tries cannot pass the limit);
-- the 20th failure blocks the device until rk_devices.unlock_blocked_until
create table if not exists rk_device_unlock_fails (
  id     bigserial primary key,
  device text not null,
  at     timestamptz not null
);
alter table rk_devices add column if not exists unlock_blocked_until timestamptz;
create index if not exists rk_device_unlock_fails_device on rk_device_unlock_fails (device, at);
-- head-office exceptions (contract 0058 §10): what an outlet's offline work left for head office to look at;
-- kinds edge_price_drift, negative_stock, device_number_gap, rule_overridden, device_offline (0058 §11)
create table if not exists rk_exceptions (
  id          bigserial primary key,
  org_id      text not null,
  outlet      text not null default '',
  device      text not null default '',
  kind        text not null,
  ref         text not null default '',
  detail      jsonb not null default '{}',
  created_at  timestamptz not null default now(),
  resolved_by text,
  resolved_at timestamptz
);
create index if not exists rk_exceptions_org on rk_exceptions (org_id, resolved_at, created_at);
-- the hourly head-office digest (contract 0066 as built) marks what it told, so a row committed late is told by the next one
alter table rk_exceptions add column if not exists notified_at timestamptz;
create index if not exists rk_exceptions_unnotified on rk_exceptions (org_id) where notified_at is null and resolved_at is null;
-- one open device_offline per device (contract 0058 §11): concurrent sweeps of several kernel processes insert once
create unique index if not exists rk_exceptions_device_offline on rk_exceptions (org_id, device) where kind = 'device_offline' and resolved_at is null;
-- edge events (contract 0058 §4, 0006 §3): one row per idempotency key and org, kept 400 days; status accepted or
-- rejected (with code); ref is the name of the record the event wrote; payload_sha256 covers {kind, payload}
create table if not exists rk_edge_events (
  org_id         text not null,
  key            text not null,
  device         text not null,
  seq            bigint not null,
  kind           text not null,
  payload_sha256 text not null,
  status         text not null,
  code           text not null default '',
  message        text not null default '',
  ref            text not null default '',
  occurred_at    timestamptz,
  received_at    timestamptz not null default now(),
  primary key (org_id, key)
);
alter table rk_edge_events add column if not exists message text not null default '';
create index if not exists rk_edge_events_received on rk_edge_events (received_at);
-- Mulai di sini (contract 0053 §3): the org's hide flag; kernel state, not metadata and not a change set. No foreign
-- key, like rk_poll_cursors: a dev-open org has no rk_orgs row.
create table if not exists rk_onboarding (
  org_id  text primary key,
  hidden  boolean not null default false,
  by_user text not null default '',
  at      timestamptz not null default now()
);

-- Tur sorotan (contract 0053 §7): what each person did with each guided tour of the web app (seen or skipped), so a
-- tour starts once per person and not once per browser. Kernel state like rk_onboarding, keyed by the member's
-- e-mail (the actor id), not user_id: backup reads user_id as rk_members.user_id; no foreign key, a dev-open org has no
-- rk_orgs row.
create table if not exists rk_tours (
  org_id  text not null,
  email   text not null,
  tour    text not null,
  state   text not null,
  at      timestamptz not null default now(),
  primary key (org_id, email, tour)
);

-- Company connectors (contract 0033 §3): the test state of each x_ connector per org, tied to the content hash of the
-- connector file that was tested. Kernel state, not metadata. No foreign key, like rk_onboarding: a dev-open org has
-- no rk_orgs row. last_result is the scrubbed, cut answer of the last test (or {"error", "message"}), never a secret.
create table if not exists rk_connector_checks (
  org_id              text not null,
  connector           text not null,
  hash                text not null,
  state               text not null,        -- untested | tested (needs_auth is derived by the caller, never stored)
  tested_at           timestamptz,
  tested_by           text not null default '',
  last_result         jsonb,
  writes_confirmed_at timestamptz,
  writes_confirmed_by text not null default '',
  primary key (org_id, connector)
);

-- the person's own appearance (contract 0067 §4): a theme to see instead of the business one (null = follow the
-- business) and the colour mode
create table if not exists rk_user_appearance (
  user_id    bigint primary key references rk_users(id) on delete cascade,
  theme      text,
  mode       text not null default 'system',
  updated_at timestamptz not null default now()
);

-- the person's own language and time zone (contract 0125 §2): null = follow the business (config.locale,
-- config.timezone). Per person, not per organisation, like rk_user_appearance.
create table if not exists rk_user_locale (
  user_id    bigint primary key references rk_users(id) on delete cascade,
  language   text check (language in ('id', 'en')),
  timezone   text check (length(timezone) <= 64),
  updated_at timestamptz not null default now()
);

-- kernel notices (contract 0066 §4.1): the inbox, one row per recipient of an event; event_id is the event's id
-- (§2), the kernel's and the host's dedupe key. Pruned after 90 days. RLS like the model tables.
create table if not exists rk_notices (
  id        text primary key,               -- ntc_<random>
  org_id    text not null,
  event_id  text not null,
  user_id   bigint not null,                -- rk_users.id of the recipient
  kind      text not null,
  severity  text not null,
  title     text not null,
  text      text not null default '',
  link      text not null default '',
  data      jsonb not null default '{}',
  read_at   timestamptz,
  at        timestamptz not null default now(),
  seq       bigserial,                      -- arrival order: the inbox's sort and cursor
  unique (org_id, event_id, user_id)
);
create index if not exists rk_notices_user_idx on rk_notices (org_id, user_id, seq desc);
create index if not exists rk_notices_at_idx on rk_notices (at);
-- a person's mail choice per kind ('*' = every kind) when the kernel mails notices itself (§4.2)
create table if not exists rk_notice_prefs (
  org_id  text not null,
  user_id bigint not null,
  kind    text not null,
  mail    boolean not null,
  primary key (org_id, user_id, kind)
);
-- the 60 notices per minute and organisation cap (§3): one row per org and minute; dropped counts per kind until
-- they are audited once (notice.dropped)
create table if not exists rk_notice_rate (
  org_id  text not null,
  minute  timestamptz not null,
  n       int not null default 0,
  dropped jsonb not null default '{}',
  audited boolean not null default false,
  primary key (org_id, minute)
);
-- (rk_notice_rate is no longer written: slots moved to rk_notice_slots; kept so older archives restore.)
-- the per-minute caps (§3 as amended by 0103 §5): one row per notice event sent, written in the emitting transaction
-- (no second connection, no shared counter row, never a wait; a rolled-back unit gives its slot back), exact when no
-- other unit of the org and budget is emitting (a try-lock), soft otherwise. budget is system (approvals, flows, the
-- kernel) or mention (comment mentions), each with its own cap. Drops are one row per unit, minute, budget and kind with
-- their count n, audited once.
create table if not exists rk_notice_slots (
  org_id  text not null,
  minute  timestamptz not null,
  budget  text not null,
  kind    text not null,
  dropped boolean not null default false,
  audited boolean not null default false
);
alter table rk_notice_slots add column if not exists n int not null default 1;
drop index if exists rk_notice_slots_idx;
create index if not exists rk_notice_slots_kept_idx on rk_notice_slots (org_id, minute, budget) where not dropped;
-- drops: one row per unit of work, budget, minute and kind (no unique index: nothing waits on another unit's row; the
-- round-2 unique index is dropped, which also leaves databases of earlier builds with repeated drop rows valid)
alter table rk_notice_slots add column if not exists id bigserial;
drop index if exists rk_notice_slots_drop_idx;
create index if not exists rk_notice_slots_flush_idx on rk_notice_slots (minute) where dropped and not audited;
create index if not exists rk_notice_slots_id_idx on rk_notice_slots (id) where dropped;
alter table rk_notice_slots enable row level security;
alter table rk_notice_slots force row level security;
drop policy if exists rk_org on rk_notice_slots;
create policy rk_org on rk_notice_slots using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- every mention notice a comment sent (contract 0103 §5): the hourly and per-minute limits count these rows by send
-- time, so neither an edit nor a record delete (which removes the comments) resets them. Pruned after a day.
create table if not exists rk_mention_sends (
  org_id      text not null,
  author      text not null,                 -- the actor id (e-mail), as rk_comments.author
  author_kind text not null default 'user',  -- user | assistant | system
  at          timestamptz not null
);
create index if not exists rk_mention_sends_author_idx on rk_mention_sends (org_id, author, at);
create index if not exists rk_mention_sends_assistant_idx on rk_mention_sends (org_id, at) where author_kind = 'assistant';
alter table rk_mention_sends enable row level security;
alter table rk_mention_sends force row level security;
drop policy if exists rk_org on rk_mention_sends;
create policy rk_org on rk_mention_sends using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_notices enable row level security;
alter table rk_notices force row level security;
drop policy if exists rk_org on rk_notices;
create policy rk_org on rk_notices using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_notice_prefs enable row level security;
alter table rk_notice_prefs force row level security;
drop policy if exists rk_org on rk_notice_prefs;
create policy rk_org on rk_notice_prefs using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- the scheduler's pause (contract 0070): one row, set by `rangka scheduler pause|resume`, read by every tick
create table if not exists rk_scheduler_state (
  id           int primary key default 1 check (id = 1),
  paused       boolean not null default false,
  paused_until timestamptz,                  -- the pause ends here; a tick past it records the end (resumed_by system)
  reason       text not null default '',
  paused_at    timestamptz,                  -- when the current or last pause started
  paused_by    text not null default '',
  resumed_at   timestamptz,                  -- when the last pause ended (resume, or its until)
  resumed_by   text not null default ''
);
-- customer links to one document (contract 0073 §3): only sha256(token) is kept, so a copy of the database never
-- yields a working link. RLS like the model tables; the public route sets rangka.org from the link's path first.
create table if not exists rk_portal_links (
  id           text primary key,            -- pl_<random>
  org_id       text not null,
  page         text not null,
  model        text not null,
  record       text not null,
  token_hash   bytea not null unique,
  expires_at   timestamptz not null,
  revoked_at   timestamptz,
  created_by   text not null,
  created_at   timestamptz not null default now(),
  last_view_at timestamptz,
  views        bigint not null default 0
);
create index if not exists rk_portal_links_record_idx on rk_portal_links (org_id, page, record);
-- open and receipt links (contract 0109 §1): an open link has no token and no expiry, one per record, found by its
-- slug; a receipt link is a token link to a finished document. Existing rows are token links and stay valid.
alter table rk_portal_links add column if not exists kind      text not null default 'token';  -- token | open | receipt
alter table rk_portal_links add column if not exists slug      text;                          -- open links only; '' is the page's single link
alter table rk_portal_links add column if not exists closed_at timestamptz;                   -- closing keeps the row, so its slug stays taken
alter table rk_portal_links alter column token_hash drop not null;
alter table rk_portal_links alter column expires_at drop not null;
do $$ begin
  if not exists (select 1 from pg_constraint where conname = 'rk_portal_links_kind_check' and conrelid = 'rk_portal_links'::regclass) then
    alter table rk_portal_links add constraint rk_portal_links_kind_check
      check (kind in ('token','open','receipt') and (kind = 'open') = (token_hash is null));
  end if;
end $$;
create unique index if not exists rk_portal_links_open_slug   on rk_portal_links (org_id, page, slug)   where kind = 'open';
create unique index if not exists rk_portal_links_open_record on rk_portal_links (org_id, page, record) where kind = 'open';
alter table rk_portal_links enable row level security;
alter table rk_portal_links force row level security;
drop policy if exists rk_org on rk_portal_links;
create policy rk_org on rk_portal_links using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- files a visitor uploaded to an intake page and not yet sent with the form (contract 0129 §2): one row per file, its
-- blob in the files capability under the org; a submit moves it to rk_attachments, the minute chores drop rows past
-- expires_at (and each blob no other row holds). In no backup archive: rows live an hour.
create table if not exists rk_portal_uploads (
  id           text primary key,            -- pu_<32 hex>
  org_id       text not null,
  link_id      text not null,               -- the open link (rk_portal_links.id) it was uploaded through
  sha256       text not null,
  filename     text not null,
  content_type text not null,
  size         bigint not null,
  created_at   timestamptz not null default now(),
  expires_at   timestamptz not null
);
create index if not exists rk_portal_uploads_link_idx on rk_portal_uploads (org_id, link_id, created_at);
create index if not exists rk_portal_uploads_expires_idx on rk_portal_uploads (expires_at);
create index if not exists rk_portal_uploads_blob_idx on rk_portal_uploads (org_id, sha256);
-- the files open links attached today, for the per-link daily cap on uploads (contract 0129 §2)
create index if not exists rk_attachments_portal_idx on rk_attachments (org_id, created_by, created_at) where created_by like 'portal:%';
alter table rk_portal_uploads enable row level security;
alter table rk_portal_uploads force row level security;
drop policy if exists rk_org on rk_portal_uploads;
create policy rk_org on rk_portal_uploads using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- web pages (contract 0158 §4): the posts of a blog page, written by the page's sharers in the app. A slug is unique per
-- (org, page) and fixed once the post was published; published_at is set by the first publish and kept after.
create table if not exists rk_web_posts (
  id           text primary key,            -- wp_<32 hex>
  org_id       text not null,
  page         text not null,               -- the blog page (portal/<page>.rk, type page with blog)
  slug         text not null,
  title        text not null,
  summary      text not null default '',
  body         text not null default '',    -- the Markdown subset of contract 0111 §3
  category     text not null default '',
  cover        text not null default '',    -- wm_<32 hex> or an https address
  status       text not null default 'draft',   -- draft | published
  published_at timestamptz,
  created_by   text not null,
  created_at   timestamptz not null default now(),
  updated_by   text not null,
  updated_at   timestamptz not null default now()
);
create unique index if not exists rk_web_posts_slug on rk_web_posts (org_id, page, slug);
create index if not exists rk_web_posts_list_idx on rk_web_posts (org_id, page, status, published_at desc);
alter table rk_web_posts enable row level security;
alter table rk_web_posts force row level security;
drop policy if exists rk_org on rk_web_posts;
create policy rk_org on rk_web_posts using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- pictures of web pages and posts (contract 0158 §4): the bytes in the row (at most 1 MB, 500 per org), public by id
create table if not exists rk_web_media (
  id           text primary key,            -- wm_<32 hex>
  org_id       text not null,
  content_type text not null,               -- image/jpeg, image/png or image/webp, sniffed
  size         integer not null,
  width        integer not null,
  height       integer not null,
  data         bytea not null,
  created_by   text not null,
  created_at   timestamptz not null default now()
);
create index if not exists rk_web_media_org_idx on rk_web_media (org_id, created_at desc);
alter table rk_web_media enable row level security;
alter table rk_web_media force row level security;
drop policy if exists rk_org on rk_web_media;
create policy rk_org on rk_web_media using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- login protection (contract 0099 §3, §7): failures and locks per key, made from what the caller typed (never from
-- whether the account exists): p:<sha256 email>|<address> (pair), i:<address> (address, IPv6 by /64), a:<sha256 email>
-- (account). In no backup archive; rows untouched for 2 days are pruned by rangka serve.
create table if not exists rk_auth_throttle (
  key          text primary key,
  fails        int not null default 0,
  last_fail_at timestamptz,
  locked_until timestamptz,
  locks        int not null default 0,          -- locks since the key last cleared: each doubles the next one
  last_lock_at timestamptz
);
create index if not exists rk_auth_throttle_touched on rk_auth_throttle (greatest(last_fail_at, last_lock_at));
-- two-factor sign-in (contract 0100 §3, §10): one TOTP secret per account, sealed under the _kernel data key of
-- rk_org_keys (key_id = its dek_id; '' = stored unsealed by a kernel without a KEK). confirmed_at is null while the
-- enrolment waits for its first code. last_step is the last accepted 30-second step: a code works once.
create table if not exists rk_two_factor (
  user_id      bigint primary key references rk_users(id) on delete cascade,
  secret       bytea not null,
  nonce        bytea not null default '\x',
  key_id       text not null default '',
  confirmed_at timestamptz,
  last_step    bigint not null default 0,
  created_at   timestamptz not null default now()
);
-- recovery codes (contract 0100 §5): sha256 of each code; used_at set when it is used (once)
create table if not exists rk_two_factor_recovery (
  user_id   bigint not null references rk_users(id) on delete cascade,
  code_hash text not null,
  used_at   timestamptz,
  primary key (user_id, code_hash)
);
-- a session waiting for its second step (contract 0100 §4): stage two_factor or enrol ('' = full); two_factor is true
-- on a full session that passed one; tries counts wrong codes in a pending session (the 5th ends it)
alter table rk_sessions add column if not exists stage text not null default '';
alter table rk_sessions add column if not exists two_factor boolean not null default false;
alter table rk_sessions add column if not exists tries int not null default 0;
-- the generation of the account's rk_known cookies (contract 0099 §3): a password change, a two-factor reset or "keluar
-- dari semua perangkat" raises it, and every earlier rk_known stops counting
alter table rk_users add column if not exists known_gen int not null default 0;
-- proof before a first enrolment from a pending session (contract 0100 §3): an enrolment code an owner or the operator
-- handed over after a reset (sha256, 72 hours, one use) ...
create table if not exists rk_two_factor_grants (
  user_id    bigint primary key references rk_users(id) on delete cascade,
  code_hash  text not null,
  created_by text not null default '',
  expires_at timestamptz not null
);
-- ... or a code mailed to the account (sha256 on the pending session, 10 minutes); proven once either was right
alter table rk_sessions add column if not exists proof_hash text not null default '';
alter table rk_sessions add column if not exists proof_until timestamptz;
alter table rk_sessions add column if not exists proof_sent_at timestamptz;
alter table rk_sessions add column if not exists proven boolean not null default false;
-- a session held by the rule of contract 0100 §4 (it should have passed the second step and did not): before it may
-- enrol it proves the password again when no other proof applies
alter table rk_sessions add column if not exists held boolean not null default false;
-- record history (contract 0101 §1): one row per store write of a document, the diff of the fields it changed, tied
-- to the record's incarnation by rid (r_<model>._rid, kept across a submit's renaming; a re-created name is another
-- incarnation). No foreign keys: a version outlives its record (#350 Sampah) and never points at sessions or users
-- (restore order). RLS like the model tables.
create table if not exists rk_record_versions (
  id         bigserial primary key,
  org_id     text not null,
  model      text not null,
  rid        uuid,                          -- the record's incarnation (r_<model>._rid)
  name       text not null,                 -- the record's name when this version was written
  op         text not null,                 -- created, updated, submitted, cancelled, deleted, restored (0104)
  at         timestamptz not null default now(),
  actor      text not null default '',
  actor_kind text not null default '',      -- person, token, assistant, device, guest, system
  via        text not null default '',      -- api, mcp, import, device, portal, schedule, job, connector
  flow       text not null default '',
  run_id     text not null default '',
  hook       text not null default '',
  token_id   bigint,                        -- rk_tokens.id of an API token (not a foreign key)
  device     text not null default '',
  changes    jsonb not null default '{}'
);
-- databases made by builds of this table before rid (never released): their versions have no rid and are never listed
alter table rk_record_versions add column if not exists rid uuid;
drop index if exists rk_record_versions_record_idx;
create index if not exists rk_record_versions_rid_idx on rk_record_versions (org_id, rid, id desc);
create index if not exists rk_record_versions_name_idx on rk_record_versions (org_id, model, name);
create index if not exists rk_record_versions_at_idx on rk_record_versions (org_id, at);
alter table rk_record_versions enable row level security;
alter table rk_record_versions force row level security;
drop policy if exists rk_org on rk_record_versions;
create policy rk_org on rk_record_versions using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- Sampah, the restore bin (contract 0104 §1): one row per deleted record of a model that keeps a bin, the whole record
-- (child rows included) and its attachment rows, keyed by the record's incarnation (rid), so a restore brings back the
-- same uid and its history reads on. No foreign keys. RLS like the model tables.
create table if not exists rk_deleted_records (
  id          bigserial primary key,
  org_id      text not null,
  model       text not null,
  rid         uuid not null,                -- the record's incarnation (r_<model>._rid)
  name        text not null,                -- the record's name when it was deleted
  title       text not null default '',     -- the model's title_field value then
  record      jsonb not null,               -- the record as stored, with system columns and child rows
  attachments jsonb not null default '[]',  -- its rk_attachments rows (the blobs stay until a purge)
  size        integer not null default 0,   -- bytes of record and attachments
  deleted_at  timestamptz not null default now(),
  deleted_by  text not null default '',
  actor_kind  text not null default '',     -- person, token, assistant, device, guest, system
  via         text not null default '',     -- api, mcp, import, device, portal, schedule, job, connector
  cascade_of  uuid                          -- contract 0106 §4: the uid of the record whose delete cascaded to this one
);
alter table rk_deleted_records add column if not exists cascade_of uuid;
create index if not exists rk_deleted_records_cascade_idx on rk_deleted_records (org_id, cascade_of) where cascade_of is not null;
create unique index if not exists rk_deleted_records_rid_idx on rk_deleted_records (org_id, rid);
create index if not exists rk_deleted_records_list_idx on rk_deleted_records (org_id, id desc);
create index if not exists rk_deleted_records_name_idx on rk_deleted_records (org_id, model, name);
create index if not exists rk_deleted_records_at_idx on rk_deleted_records (org_id, deleted_at);
create index if not exists rk_deleted_records_files_idx on rk_deleted_records using gin (attachments jsonb_path_ops);
alter table rk_deleted_records enable row level security;
alter table rk_deleted_records force row level security;
drop policy if exists rk_org on rk_deleted_records;
create policy rk_org on rk_deleted_records using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- comments on records (contract 0103): keyed by the record's current name; a submit moves them, a record delete removes
-- them in its transaction. The author is the actor id (e-mail), as rk_views keeps it: no user_id column (a backup reads
-- user_id as rk_members.user_id) and no foreign key to rk_users or rk_sessions (restores load in key order). mentions
-- holds rk_users ids. RLS like the model tables.
create table if not exists rk_comments (
  id          text primary key,              -- cmt_<random>
  org_id      text not null,
  model       text not null,
  record      text not null,
  author      text not null,
  author_kind text not null default 'user',  -- user | assistant | system
  body        text not null default '',      -- '' once deleted
  mentions    bigint[] not null default '{}',
  notified    bigint[] not null default '{}', -- every member ever told about this comment; only grows (0103 §5)
  created_at  timestamptz not null default now(),
  edited_at   timestamptz,
  deleted     boolean not null default false,
  deleted_at  timestamptz,
  deleted_by  text not null default '',
  seq         bigserial                      -- arrival order: the list's sort and cursor
);
alter table rk_comments add column if not exists notified bigint[] not null default '{}';
create index if not exists rk_comments_record_idx on rk_comments (org_id, model, record, seq desc);
create index if not exists rk_comments_author_idx on rk_comments (org_id, author, created_at desc);
-- the record's incarnation (contract 0103 §7): set on insert from r_<model>._rid; rows written before it, or while the
-- record's uid was still empty, are filled by the record uid backfill (store.BackfillCommentRIDs)
alter table rk_comments add column if not exists rid uuid;
create index if not exists rk_comments_rid_idx on rk_comments (org_id, rid, seq desc);
create index if not exists rk_comments_norid_idx on rk_comments (model) where rid is null;
alter table rk_comments enable row level security;
alter table rk_comments force row level security;
drop policy if exists rk_org on rk_comments;
create policy rk_org on rk_comments using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- assignments on records (contract 0113): one row per assignee, keyed by the record's current name like rk_comments (a
-- submit moves them, a record delete removes them). assignee is the rk_users id (not called user_id: a backup would
-- narrow it to current members); assigned_by and closed_by are actor ids. At most one open assignment per person and
-- record. RLS like the model tables.
create table if not exists rk_assignments (
  id           text primary key,              -- asg_<random>
  org_id       text not null,
  model        text not null,
  record       text not null,
  assignee     bigint not null,
  assigned_by  text not null,
  by_kind      text not null default 'user',  -- user | assistant
  due_on       date,
  note         text not null default '',
  state        text not null default 'open',  -- open | done | cancelled
  created_at   timestamptz not null default now(),
  closed_at    timestamptz,
  closed_by    text not null default '',
  overdue_told boolean not null default false, -- the overdue notice for the current due_on went out (0113 §5)
  seq          bigserial
);
create unique index if not exists rk_assignments_open_uq on rk_assignments (org_id, model, record, assignee) where state = 'open';
create index if not exists rk_assignments_mine_idx on rk_assignments (org_id, assignee, state, due_on);
create index if not exists rk_assignments_record_idx on rk_assignments (org_id, model, record, seq desc);
create index if not exists rk_assignments_by_idx on rk_assignments (org_id, assigned_by, created_at desc);
create index if not exists rk_assignments_overdue_idx on rk_assignments (due_on) where state = 'open' and not overdue_told;
alter table rk_assignments enable row level security;
alter table rk_assignments force row level security;
drop policy if exists rk_org on rk_assignments;
create policy rk_org on rk_assignments using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- assignment rules (contract 0150 §3): the turn of each rule, taken for update by the write that picks, so two
-- records created at once pick one after the other. last_user is the rk_users id picked last (not called user_id:
-- an org archive keeps the turn whoever it names). RLS like the model tables.
create table if not exists rk_assign_turns (
  org_id     text not null,
  model      text not null,
  rule       text not null,
  last_user  bigint,
  picks      bigint not null default 0,
  updated_at timestamptz not null default now(),
  primary key (org_id, model, rule)
);
alter table rk_assign_turns enable row level security;
alter table rk_assign_turns force row level security;
drop policy if exists rk_org on rk_assign_turns;
create policy rk_org on rk_assign_turns using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- follow, tags and shares (contract 0151 §1): per-record side tables keyed by the record's current name like
-- rk_comments (a submit or rename moves them, a merge joins them, a record delete removes them). user_id is the member,
-- so an org archive keeps current members' rows only. A revoked share stays as the record of who had access. RLS like
-- the model tables.
create table if not exists rk_follows (
  org_id     text not null,
  model      text not null,
  record     text not null,
  user_id    bigint not null,
  created_at timestamptz not null default now(),
  primary key (org_id, model, record, user_id)
);
create index if not exists rk_follows_user_idx on rk_follows (org_id, user_id);
alter table rk_follows enable row level security;
alter table rk_follows force row level security;
drop policy if exists rk_org on rk_follows;
create policy rk_org on rk_follows using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
create table if not exists rk_record_tags (
  org_id     text not null,
  model      text not null,
  record     text not null,
  tag        text not null,
  created_by text not null,
  created_at timestamptz not null default now(),
  primary key (org_id, model, record, tag)
);
create index if not exists rk_record_tags_tag_idx on rk_record_tags (org_id, model, tag);
alter table rk_record_tags enable row level security;
alter table rk_record_tags force row level security;
drop policy if exists rk_org on rk_record_tags;
create policy rk_org on rk_record_tags using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
create table if not exists rk_shares (
  id         text primary key,              -- shr_<random>
  org_id     text not null,
  model      text not null,
  record     text not null,
  user_id    bigint not null,
  access     text not null,                 -- read | write
  shared_by  text not null,
  created_at timestamptz not null default now(),
  revoked_at timestamptz,
  revoked_by text not null default '',
  seq        bigserial
);
create unique index if not exists rk_shares_live_uq on rk_shares (org_id, model, record, user_id) where revoked_at is null;
create index if not exists rk_shares_user_idx on rk_shares (org_id, user_id, seq desc) where revoked_at is null;
alter table rk_shares enable row level security;
alter table rk_shares force row level security;
drop policy if exists rk_org on rk_shares;
create policy rk_org on rk_shares using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- bulk field edits (contract 0119): one field set to one value on up to 1,000 records by a bulk_edit job, in slices
-- that resume at names[done]. value is the value as sent; errors one entry per refused record. Only the person who
-- started one reads it (created_by). RLS like the model tables; the notice chores prune rows ended 90 days ago.
create table if not exists rk_bulk_edits (
  id          text primary key,               -- blk_<random>
  org_id      text not null,
  model       text not null,
  field       text not null,
  value       jsonb,
  names       jsonb not null default '[]',
  state       text not null default 'queued', -- queued | running | done | cancelled | failed
  total       int not null default 0,
  done        int not null default 0,
  updated     int not null default 0,
  failed      int not null default 0,
  skipped     int not null default 0,
  errors      jsonb not null default '[]',
  actor       jsonb not null,                 -- {id, user, roles, outlets, via} at start
  created_by  text not null,
  job_id      bigint,
  created_at  timestamptz not null default now(),
  started_at  timestamptz,
  finished_at timestamptz
);
create index if not exists rk_bulk_edits_mine_idx on rk_bulk_edits (org_id, created_by, created_at desc);
create index if not exists rk_bulk_edits_open_idx on rk_bulk_edits (org_id, created_by) where state in ('queued', 'running');
create index if not exists rk_bulk_edits_finished_idx on rk_bulk_edits (finished_at) where finished_at is not null;
alter table rk_bulk_edits enable row level security;
alter table rk_bulk_edits force row level security;
drop policy if exists rk_org on rk_bulk_edits;
create policy rk_org on rk_bulk_edits using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));

-- the record timeline (contract 0105): every source is read as one ordered index scan of a record incarnation (rid,
-- r_<model>._rid), newest first. Approvals, attachments and notices get the uid on insert; rows from before it are
-- read by name (approvals and attachments, from the record's creation on) or not at all (notices).
create index if not exists rk_record_versions_rid_at_idx on rk_record_versions (org_id, rid, at desc, id desc);
create index if not exists rk_comments_rid_at_idx on rk_comments (org_id, rid, created_at desc, seq desc);
alter table rk_approvals add column if not exists rid uuid;
create index if not exists rk_approvals_rid_idx on rk_approvals (org_id, rid, requested_at desc) where rid is not null;
create index if not exists rk_approvals_rid_decided_idx on rk_approvals (org_id, rid, decided_at desc) where rid is not null and decided_at is not null;
alter table rk_attachments add column if not exists rid uuid;
create index if not exists rk_attachments_rid_idx on rk_attachments (org_id, rid, created_at desc) where rid is not null;
alter table rk_notices add column if not exists rid uuid;
create index if not exists rk_notices_rid_idx on rk_notices (org_id, user_id, rid, at desc) where rid is not null;
-- saved views (contract 0102): a person's or a team's list settings for one model. Org data, not metadata (no change
-- set). The owner is the creator's e-mail (the actor id), as rk_tours keeps it: no user_id column (a backup reads
-- user_id as rk_members.user_id) and no foreign key to rk_users or rk_sessions (restores load in key order). RLS like
-- the model tables.
create table if not exists rk_views (
  id          text primary key,              -- vw_<random>
  org_id      text not null,
  model       text not null,
  owner       text not null,
  name        text not null,
  view_type   text not null default 'list',
  filter      text not null default '',      -- CEL, and-ed with filter_rows
  filter_rows jsonb not null default '[]',
  columns     text[] not null default '{}',
  sort        text not null default '',
  group_by    text not null default '',
  board       text not null default '',
  page_size   int not null default 0,        -- 0 = the list's own
  shared_with text[] not null default '{}',  -- roles; '*' = every member; empty = personal
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
);
-- who wrote the current filter and rows (contract 0102 §4.3): the author learns which fields are gone. Rows saved
-- before the column take their owner ('' still reads as the owner); 'left:<e-mail>' once that member left
alter table rk_views add column if not exists filter_by text not null default '';
-- a saved pivot's rows, cols and values (contract 0120 §4); '{}' for every other view type
alter table rk_views add column if not exists pivot jsonb not null default '{}';
update rk_views set filter_by = owner where filter_by = '';
create unique index if not exists rk_views_name_idx on rk_views (org_id, model, owner, lower(name));
-- a role's default view of a model (contract 0102 §6); deleted with its view in the same transaction (no foreign key)
create table if not exists rk_view_defaults (
  org_id  text not null,
  model   text not null,
  role    text not null,
  view_id text not null,
  set_by  text not null default '',
  at      timestamptz not null default now(),
  primary key (org_id, model, role)
);
alter table rk_views enable row level security;
alter table rk_views force row level security;
drop policy if exists rk_org on rk_views;
create policy rk_org on rk_views using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_view_defaults enable row level security;
alter table rk_view_defaults force row level security;
drop policy if exists rk_org on rk_view_defaults;
create policy rk_org on rk_view_defaults using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- package data steps already applied (contract 0004 §6.4): one row per unit and step id, so each runs once.
-- Installation-wide like rk_migrations (no org_id); reverse_sql undoes the step.
create table if not exists rk_package_steps (
  unit        text not null,
  step_id     text not null,
  applied_at  timestamptz not null default now(),
  reverse_sql text not null,
  primary key (unit, step_id)
);
-- the active environment of a connector per org (contract 0079 §2): no row = the connector's default (its first
-- test environment, else the first listed). Kernel state like rk_connector_checks; a dev-open org has no rk_orgs row.
create table if not exists rk_connector_environments (
  org_id      text not null,
  connector   text not null,
  environment text not null,
  set_by      text not null default '',
  set_at      timestamptz not null default now(),
  primary key (org_id, connector)
);
-- every connector the kernel has loaded and whether it declared environments then (contract 0079 §2). A connector
-- that gains environments (a row with environments false) has its key-holding orgs seeded once; one first seen with
-- environments is new (created with them) and is never seeded, except on the very first load (an empty table: keys
-- set before environments existed).
create table if not exists rk_connector_env_seen (
  connector    text primary key,
  environments boolean not null,
  at           timestamptz not null default now()
);
-- connector OAuth consent in flight (contract 0090 §4): 10 minutes, one use, bound to the person and org that started
-- it. Only sha256(state) is kept; the PKCE verifier is sent to the token endpoint, so it is kept as is.
create table if not exists rk_oauth_states (
  state_hash   text primary key,
  org_id       text not null,
  connector    text not null,
  person       text not null,               -- the person (email) who pressed Sambungkan
  app_source   text not null,               -- owner | site | host (contract 0090 §3)
  app_name     text not null default '',
  client_hash  text not null,               -- sha256 of source|app|client_id: the code is redeemed by the same client
  account_hash text not null,               -- sha256 of the connector's non-secret auth fields at start
  verifier     text not null,
  scopes       text not null,
  return_to    text not null,
  expires_at   timestamptz not null,
  created_at   timestamptz not null default now()
);
create index if not exists rk_oauth_states_expires on rk_oauth_states (expires_at);
alter table rk_oauth_states enable row level security;
alter table rk_oauth_states force row level security;
drop policy if exists rk_org on rk_oauth_states;
create policy rk_org on rk_oauth_states using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- a connector connected through consent (contract 0090 §4): which app issued its tokens, so the refresh uses the same
-- client (§5). The tokens themselves are rk_secrets rows. A pasted token deletes the row.
create table if not exists rk_oauth_connections (
  org_id       text not null,
  connector    text not null,
  app_source   text not null,
  app_name     text not null default '',
  client_hash  text not null,
  account      text not null default '',    -- the vendor account's label (userinfo), not a credential
  scopes       text not null default '',
  connected_by text not null,
  connected_at timestamptz not null default now(),
  primary key (org_id, connector)
);
alter table rk_oauth_connections enable row level security;
alter table rk_oauth_connections force row level security;
drop policy if exists rk_org on rk_oauth_connections;
create policy rk_org on rk_oauth_connections using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- outbound webhooks (contract 0092): one row per subscription and org. Owner-created ones (wh_<hex>) hold their
-- settings; a declared one (site.<name>, system.rk webhooks) gets its row when the org's owner activates it and reads
-- its settings from system.rk. The signing secret is sealed with the org's data key (rk_org_keys), never in the clear;
-- prev_* is the replaced secret, which still signs until prev_until (§3).
create table if not exists rk_webhooks (
  id                   text not null,
  org_id               text not null,
  source               text not null default 'api',   -- api | site
  name                 text not null default '',      -- a declared one's name
  label                text not null default '',
  url                  text not null default '',
  events               jsonb not null default '[]',
  filter               text not null default '',
  role                 text not null default '',
  rate_per_minute      int not null default 60,
  enabled              boolean not null default true,
  disabled_reason      text not null default '',      -- '' | owner | failures
  consecutive_failures int not null default 0,
  decl_hash            text not null default '',   -- a declared one: the declaration the owner activated (§1)
  decl_notified        text not null default '',   -- the changed declaration the owner was told about
  secret_ct            bytea,
  secret_nonce         bytea,
  secret_dek           text,
  secret_version       int not null default 0,
  secret_at            timestamptz,
  prev_ct              bytea,
  prev_nonce           bytea,
  prev_dek             text,
  prev_version         int,
  prev_until           timestamptz,
  created_by           text not null default '',
  created_at           timestamptz not null default now(),
  updated_at           timestamptz not null default now(),
  primary key (org_id, id)
);
-- one row per delivery (msg_<hex>, the webhook-id header): the body exactly as signed, the state and the scrubbed
-- attempts (§10). Rows older than 30 days are removed by the delivery job.
create table if not exists rk_webhook_deliveries (
  id            text not null,
  org_id        text not null,
  webhook_id    text not null,
  type          text not null,
  model         text not null default '',
  record        text not null default '',
  body          text not null,
  status        text not null default 'pending',   -- pending, retrying, delivered, failed, skipped, simulated
  attempts      int not null default 0,
  attempt_log   jsonb not null default '[]',
  last_code     int,
  last_error    text not null default '',
  last_response text not null default '',
  test          boolean not null default false,
  decl_hash     text not null default '',          -- a declared subscription's activated declaration when queued
  event_at      timestamptz not null,
  created_at    timestamptz not null default now(),
  next_at       timestamptz,
  finished_at   timestamptz,
  primary key (org_id, id)
);
create index if not exists rk_webhook_deliveries_wh_idx on rk_webhook_deliveries (org_id, webhook_id, created_at desc);
create index if not exists rk_webhook_deliveries_at_idx on rk_webhook_deliveries (created_at);
create index if not exists rk_webhook_deliveries_open_idx on rk_webhook_deliveries (org_id, webhook_id, created_at)
  where status in ('pending', 'retrying');
-- attempts per subscription and minute (§8)
create table if not exists rk_webhook_rate (
  org_id     text not null,
  webhook_id text not null,
  minute     timestamptz not null,
  n          int not null default 0,
  primary key (org_id, webhook_id, minute)
);
alter table rk_webhooks enable row level security;
alter table rk_webhooks force row level security;
drop policy if exists rk_org on rk_webhooks;
create policy rk_org on rk_webhooks using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_webhook_deliveries enable row level security;
alter table rk_webhook_deliveries force row level security;
drop policy if exists rk_org on rk_webhook_deliveries;
create policy rk_org on rk_webhook_deliveries using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_webhook_rate enable row level security;
alter table rk_webhook_rate force row level security;
drop policy if exists rk_org on rk_webhook_rate;
create policy rk_org on rk_webhook_rate using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- enterprise identity (contract 0096): per organisation SAML settings and SP key pair, SAML requests in flight
-- (10 minutes, one use), the assertion replay cache, SCIM tokens (only the sha256 is kept) and SCIM-managed people.
-- No RLS: like rk_members and rk_tokens, the sign-in routes read them before any organisation is chosen.
create table if not exists rk_org_sso (
  org_id        text primary key,
  enabled       boolean not null default false,
  label         text not null default '',
  idp_entity_id text not null default '',
  idp_sso_url   text not null default '',
  idp_certs     text[] not null default '{}',   -- PEM signing certificates of the provider
  metadata_url  text not null default '',
  attr_email    text not null default '',
  attr_name     text not null default '',
  attr_groups   text not null default '',
  role_map      jsonb not null default '[]',    -- [{group, role}], first match wins
  jit           boolean not null default false,
  jit_role      text not null default '',
  domains       text[] not null default '{}',
  sso_required  boolean not null default false,
  scim_role     text not null default '',
  updated_by    text not null default '',
  updated_at    timestamptz not null default now()
);
-- each organisation's SP key pair (decrypts assertions, signs AuthnRequests). Like rk_keys it has no org_id column on
-- purpose: an organisation's archive leaves it out (contract 0096 §1), and the kernel makes a new pair when it is missing.
create table if not exists rk_sso_keys (
  sp_org     text primary key,
  key_pem    text not null,
  cert_pem   text not null,
  created_at timestamptz not null default now()
);
-- set when the kernel made a new pair for settings that had lost theirs (restore), cleared when the owner acknowledges
alter table rk_sso_keys add column if not exists regenerated_at timestamptz;
alter table rk_org_sso drop column if exists sp_key_pem;
alter table rk_org_sso drop column if exists sp_cert_pem;
create table if not exists rk_saml_requests (
  request_id   text primary key,              -- the AuthnRequest ID; InResponseTo must name it
  org_id       text not null,
  relay_hash   text not null,                 -- sha256 of the RelayState (a lookup key, never a URL)
  browser_hash text not null,                 -- sha256 of the rk_saml cookie set at start
  to_path      text not null,
  link_user    bigint,                        -- an account asking to link this sign-in (contract 0096 §3.2)
  expires_at   timestamptz not null
);
create unique index if not exists rk_saml_requests_relay on rk_saml_requests (org_id, relay_hash);
create table if not exists rk_saml_assertions (
  org_id       text not null,
  assertion_id text not null,
  expires_at   timestamptz not null,
  primary key (org_id, assertion_id)
);
create table if not exists rk_scim_tokens (
  id           bigserial primary key,
  org_id       text not null,
  name         text not null default '',
  token_hash   text not null unique,
  created_by   text not null,
  created_at   timestamptz not null default now(),
  last_used_at timestamptz,
  expires_at   timestamptz
);
create table if not exists rk_scim_users (
  org_id      text not null,
  user_id     bigint not null references rk_users(id) on delete cascade,
  user_name   text not null,
  external_id text not null default '',
  active      boolean not null default true,
  role        text not null,                  -- the role to give back when active turns true again
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now(),
  primary key (org_id, user_id)
);
create unique index if not exists rk_scim_users_name on rk_scim_users (org_id, lower(user_name));
-- company directory sign-in (contract 0153): one LDAP / Active Directory per organisation, searched with a service
-- account whose password is sealed with the organisation's data key (AAD rk_org_ldap|<org>). No RLS, like rk_org_sso:
-- the sign-in route reads it before any organisation is chosen. require_group on both providers gates sign-in on a
-- mapped group (contract 0153 §5).
alter table rk_org_sso add column if not exists require_group boolean not null default false;
create table if not exists rk_org_ldap (
  org_id              text primary key,
  enabled             boolean not null default false,
  label               text not null default '',
  url                 text not null default '',
  start_tls           boolean not null default false,
  ca_cert             text not null default '',
  bind_dn             text not null default '',
  bind_password_ct    bytea,
  bind_password_nonce bytea,
  bind_password_dek   text not null default '',
  user_base           text not null default '',
  user_attr           text not null default 'uid',
  user_filter         text not null default '',
  attr_id             text not null default '',
  attr_email          text not null default 'mail',
  attr_name           text not null default '',
  attr_groups         text not null default 'memberOf',
  group_base          text not null default '',
  nested              boolean not null default false,
  role_map            jsonb not null default '[]',
  require_group       boolean not null default false,
  jit                 boolean not null default false,
  jit_role            text not null default '',
  domains             text[] not null default '{}',
  required            boolean not null default false,
  updated_by          text not null default '',
  updated_at          timestamptz not null default now()
);
-- a member's devices for push notifications (contract 0098 §2): Web Push subscriptions (endpoint, p256dh, auth) and
-- FCM registration tokens (endpoint holds the token). Scoped to the membership: removing the member or the user
-- removes them. key_hash = sha256(endpoint): the same browser in the same org is one row, whoever subscribed it last.
create table if not exists rk_push_subscriptions (
  id           text primary key,              -- psh_<random>
  org_id       text not null,
  user_id      bigint not null,
  kind         text not null check (kind in ('webpush', 'fcm')),
  endpoint     text not null,
  key_hash     text not null,
  p256dh       bytea,
  auth         bytea,
  platform     text not null default 'web',
  label        text not null default '',
  created_at   timestamptz not null default now(),
  last_used_at timestamptz,
  failures     int not null default 0,
  last_error   text not null default '',
  -- the credential that registered it (review 18.14b M3): signing out, revoking a paired device or the member's
  -- tokens deletes the device with it; opening the app re-attaches it to the current session
  session_id   text references rk_sessions (id) on delete cascade,
  token_id     bigint references rk_tokens (id) on delete cascade,
  vapid_key    text not null default '',      -- webpush: KeyID of the VAPID key it was made with (never sent to under another)
  failing_since timestamptz,                  -- the first of the current run of refusals (deleted at 5 spanning 24 h)
  foreign key (org_id, user_id) references rk_members (org_id, user_id) on delete cascade,
  unique (org_id, key_hash),
  constraint rk_push_subscriptions_credential check ((session_id is null) <> (token_id is null))
);
alter table rk_push_subscriptions add column if not exists session_id text references rk_sessions (id) on delete cascade;
alter table rk_push_subscriptions add column if not exists token_id bigint references rk_tokens (id) on delete cascade;
alter table rk_push_subscriptions add column if not exists vapid_key text not null default '';
alter table rk_push_subscriptions add column if not exists failing_since timestamptz;
-- a database made before the credential link: rows without one are never delivered, so they go, and the check holds
delete from rk_push_subscriptions where session_id is null and token_id is null;
alter table rk_push_subscriptions drop constraint if exists rk_push_subscriptions_check; -- its unnamed first form
alter table rk_push_subscriptions drop constraint if exists rk_push_subscriptions_credential;
alter table rk_push_subscriptions add constraint rk_push_subscriptions_credential check ((session_id is null) <> (token_id is null));
create index if not exists rk_push_subscriptions_user_idx on rk_push_subscriptions (org_id, user_id);
create index if not exists rk_push_subscriptions_session_idx on rk_push_subscriptions (session_id);
create index if not exists rk_push_subscriptions_token_idx on rk_push_subscriptions (token_id);
alter table rk_push_subscriptions enable row level security;
alter table rk_push_subscriptions force row level security;
drop policy if exists rk_org on rk_push_subscriptions;
create policy rk_org on rk_push_subscriptions using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- session management (contract 0114 §1): where a session was last used from, with which browser, and when. Written
-- at sign-in and by a request when the address or browser changed or last_seen_at is more than a minute old.
alter table rk_sessions add column if not exists ip text not null default '';
alter table rk_sessions add column if not exists user_agent text not null default '';
alter table rk_sessions add column if not exists last_seen_at timestamptz;
create index if not exists rk_sessions_user on rk_sessions (user_id);
-- an ended session or token closes its event streams at once on every kernel (contract 0114 §4): the hub listens on
-- rk_events. A trigger, so every way a row goes (sign-out, a role change, on delete cascade from rk_users) tells it.
create or replace function rk_session_ended() returns trigger language plpgsql as $$
begin
  perform pg_notify('rk_events', json_build_object('type', 'session_end', 'id', old.id)::text);
  return old;
end $$;
create or replace function rk_token_ended() returns trigger language plpgsql as $$
begin
  perform pg_notify('rk_events', json_build_object('type', 'token_end', 'id', old.id::text)::text);
  return old;
end $$;
do $$ begin
  if not exists (select 1 from pg_trigger where tgname = 'rk_sessions_ended' and tgrelid = 'rk_sessions'::regclass) then
    create trigger rk_sessions_ended after delete on rk_sessions for each row execute function rk_session_ended();
  end if;
  if not exists (select 1 from pg_trigger where tgname = 'rk_tokens_ended' and tgrelid = 'rk_tokens'::regclass) then
    create trigger rk_tokens_ended after delete on rk_tokens for each row execute function rk_token_ended();
  end if;
end $$;
-- IP allowlist per role (contract 0114 §5): an organisation's owner limits where a role may be used from. ranges are
-- normalised addresses and CIDR ranges; a role without a row has no limit. The business's own setting: in both archives.
create table if not exists rk_ip_allowlist (
  org_id     text not null,
  role       text not null,
  ranges     text[] not null default '{}',
  updated_by text not null default '',
  updated_at timestamptz not null default now(),
  primary key (org_id, role)
);
alter table rk_ip_allowlist enable row level security;
alter table rk_ip_allowlist force row level security;
drop policy if exists rk_org on rk_ip_allowlist;
create policy rk_org on rk_ip_allowlist using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- passkeys (contract 0127 §7): WebAuthn credentials of an account. passkey_handle is the account's WebAuthn user handle
-- (32 random bytes, made with its first passkey; never the id or the email). credential is the verified credential
-- record (public key, flags, AAGUID, transports, attestation format); sign_count moves only forward with a conditional
-- update. Per account like rk_two_factor: in a whole-database archive, never in an organisation's.
alter table rk_users add column if not exists passkey_handle bytea;
create unique index if not exists rk_users_passkey_handle on rk_users (passkey_handle) where passkey_handle is not null;
create table if not exists rk_passkeys (
  id           text primary key,                -- the credential id, unpadded base64url
  user_id      bigint not null references rk_users(id) on delete cascade,
  name         text not null default '',
  credential   jsonb not null,
  sign_count   bigint not null default 0,
  created_at   timestamptz not null default now(),
  last_used_at timestamptz
);
create index if not exists rk_passkeys_user on rk_passkeys (user_id);
-- a ceremony in flight (contract 0127 §2): the WebAuthn session data between its two calls, under sha256 of the token
-- the browser holds; used once, 5 minutes. session_id binds it to the rk_sessions row that began it ('' = a sign-in
-- without a session). In no archive.
create table if not exists rk_passkey_challenges (
  id         text primary key,
  kind       text not null,
  user_id    bigint references rk_users(id) on delete cascade,
  session_id text not null default '',
  data       jsonb not null,
  expires_at timestamptz not null
);
create index if not exists rk_passkey_challenges_expires on rk_passkey_challenges (expires_at);
-- the passkey that opened a session or passed its second step: removing the passkey ends it (contract 0127 §5)
alter table rk_sessions add column if not exists passkey_id text not null default '';
-- personal data requests (contract 0128 §2): a person's request under UU PDP to get a copy of their data, correct it
-- or erase it, with its deadline and what was done. The register is kept for good (accountability); after an erasure
-- it names the subject by model and name only. No foreign keys; created_by and closed_by are actor ids (e-mails), as
-- rk_comments keeps them. RLS like the model tables; in both archives.
create table if not exists rk_data_requests (
  id          text primary key,              -- pdr_<random>
  org_id      text not null,
  kind        text not null,                 -- access | correction | erasure
  state       text not null default 'open',  -- open | done | rejected
  model       text not null,
  record      text not null,
  rid         uuid,                          -- the subject's incarnation (r_<model>._rid, or its Sampah entry's)
  requester   text not null default '',
  notes       text not null default '',
  corrections jsonb not null default '{}',
  received_at timestamptz not null,
  due_at      timestamptz not null,
  due_basis   text not null default '',      -- uu_pdp_32_2 | uu_pdp_30_1 | target
  created_by  text not null default '',
  created_at  timestamptz not null default now(),
  exported_at timestamptz,
  closed_by   text not null default '',
  closed_at   timestamptz,
  outcome     jsonb not null default '{}',
  reason      text not null default '',
  notified_at timestamptz,
  seq         bigserial
);
create index if not exists rk_data_requests_list_idx on rk_data_requests (org_id, seq desc);
create index if not exists rk_data_requests_due_idx on rk_data_requests (org_id, state, due_at);
create index if not exists rk_data_requests_subject_idx on rk_data_requests (org_id, model, record);
alter table rk_data_requests enable row level security;
alter table rk_data_requests force row level security;
drop policy if exists rk_org on rk_data_requests;
create policy rk_org on rk_data_requests using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- error log (contract 0131 §1): what failed, grouped. A group is one (org, fingerprint): the source (http, flow,
-- job), its route, flow or job kind, and the message with numbers, quoted values and ids taken out. Occurrences keep
-- the request id, the job and the flow; messages are redacted (logx) before they are stored. Occurrences live 30 days
-- and at most 100 per group, a group 90 days after it was last seen. No foreign key, so an org archive restores in any
-- table order: deleting a group deletes its occurrences in the same statement batch.
create table if not exists rk_error_groups (
  id              bigserial primary key,
  org_id          text not null,
  fingerprint     text not null,
  source          text not null,                  -- http, flow, job
  kind            text not null default '',       -- the route pattern, the flow name or the job kind
  level           text not null default 'error',  -- error, warn: of the latest occurrence
  code            text not null default '',       -- the API error code, when there is one
  message         text not null default '',       -- the latest occurrence's message, redacted
  count           bigint not null default 0,
  first_seen      timestamptz not null default now(),
  last_seen       timestamptz not null default now(),
  last_request_id text not null default '',
  resolved_at     timestamptz,
  resolved_by     text not null default '',
  unique (org_id, fingerprint)
);
create index if not exists rk_error_groups_org_seen_idx on rk_error_groups (org_id, last_seen desc);
create table if not exists rk_errors (
  id         bigserial primary key,
  org_id     text not null,
  group_id   bigint not null,
  at         timestamptz not null default now(),
  level      text not null default 'error',
  message    text not null default '',
  request_id text not null default '',
  trace_id   text not null default '',
  job_id     bigint,
  attempt    int,
  flow       text not null default '',
  model      text not null default '',
  record     text not null default '',
  actor      text not null default '',
  status     int
);
create index if not exists rk_errors_group_idx on rk_errors (group_id, at desc);
create index if not exists rk_errors_org_request_idx on rk_errors (org_id, request_id) where request_id <> '';
create index if not exists rk_errors_at_idx on rk_errors (at);
alter table rk_error_groups enable row level security;
alter table rk_error_groups force row level security;
drop policy if exists rk_org on rk_error_groups;
create policy rk_org on rk_error_groups using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_errors enable row level security;
alter table rk_errors force row level security;
drop policy if exists rk_org on rk_errors;
create policy rk_org on rk_errors using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- the job monitor (contract 0131 §2): the request that queued a job, so a job's failure joins its request
alter table rk_jobs add column if not exists request_id text not null default '';
create index if not exists rk_jobs_org_id_idx on rk_jobs (org_id, id desc);
-- scheduled delivery (contract 0121 §3): a dashboard, report or saved view sent on a cron to members, rendered as each
-- recipient when it is sent. Org data like rk_views: the owner and recipients are e-mails (no foreign key to people);
-- model is a view schedule's model ('' otherwise), so rename_model moves it and a purge deletes it.
create table if not exists rk_delivery_schedules (
  id          text primary key,              -- dlv_<random>
  org_id      text not null,
  owner       text not null,
  name        text not null,
  kind        text not null,                 -- dashboard | report | view
  source      text not null,                 -- the dashboard, report or view id
  model       text not null default '',
  params      jsonb not null default '{}',
  cron        text not null,
  channel     text not null,                 -- email | whatsapp
  format      text not null,                 -- pdf | xlsx | text
  recipients  text[] not null default '{}',
  enabled     boolean not null default true,
  next_run_at timestamptz,
  last_run_at timestamptz,
  last_result jsonb not null default '{}',
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
);
create index if not exists rk_delivery_schedules_due_idx on rk_delivery_schedules (next_run_at) where enabled;
create index if not exists rk_delivery_schedules_org_idx on rk_delivery_schedules (org_id, created_at desc);
-- one row per recipient and run (§6): a retried or duplicated job sends only to recipients without one
create table if not exists rk_delivery_sends (
  org_id    text not null,
  schedule  text not null,
  slot      timestamptz not null,
  recipient text not null,
  state     text not null,                   -- sent | skipped | failed
  reason    text not null default '',
  job       bigint,
  at        timestamptz not null default now(),
  primary key (org_id, schedule, slot, recipient)
);
alter table rk_delivery_schedules enable row level security;
alter table rk_delivery_schedules force row level security;
drop policy if exists rk_org on rk_delivery_schedules;
create policy rk_org on rk_delivery_schedules using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_delivery_sends enable row level security;
alter table rk_delivery_sends force row level security;
drop policy if exists rk_org on rk_delivery_sends;
create policy rk_org on rk_delivery_sends using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- data patches already run (contract 0134 §2): one row per org, unit and patch, written in the migration transaction
-- with the patch's writes, so each patch runs once per org. baseline marks a patch recorded at an org's first seed
-- without running (its data is the current version's). hash is the sha256 of the patch text that ran. Org data: RLS
-- like the model tables, carried by backups.
create table if not exists rk_data_patches (
  org_id     text not null,
  unit       text not null,
  patch      text not null,
  since      text not null default '',
  hash       text not null default '',
  baseline   boolean not null default false,
  created    int not null default 0,
  updated    int not null default 0,
  deleted    int not null default 0,
  applied_at timestamptz not null default now(),
  primary key (org_id, unit, patch)
);
alter table rk_data_patches enable row level security;
alter table rk_data_patches force row level security;
drop policy if exists rk_org on rk_data_patches;
create policy rk_org on rk_data_patches using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- sandboxed script runs (contract 0108 §7): one row per run of a script on the server, written after its unit of work
-- (a failed run is logged although its transaction rolled back). outcome: ok, failed (the script threw or refused), limit
-- (script_limit, the kind in error), skipped. log is console.log and rk.log output, at most 16 KiB, scrubbed like
-- connector logs (contract 0002). Kept 14 days. Org data: RLS like the model tables, carried by backups like rk_errors.
create table if not exists rk_script_runs (
  id           bigserial primary key,
  org_id       text not null,
  script       text not null,
  version      text not null default '',
  trigger      text not null default '',      -- event, api, schedule, async
  event        text not null default '',      -- the script's on:
  model        text not null default '',
  record       text not null default '',
  caller       text not null default '',      -- an api call's signed-in caller
  actor        text not null default '',      -- who the run ran as: the person, or script:<name> (run_as <role>)
  run_id       text not null default '',
  started_at   timestamptz not null default now(),
  cpu_us       bigint not null default 0,
  memory_bytes bigint not null default 0,
  calls        int not null default 0,
  outcome      text not null default 'ok',
  error        text not null default '',
  line         int not null default 0,
  log          text not null default ''
);
create index if not exists rk_script_runs_org_script_idx on rk_script_runs (org_id, script, started_at desc);
create index if not exists rk_script_runs_started_idx on rk_script_runs (started_at);
alter table rk_script_runs enable row level security;
alter table rk_script_runs force row level security;
drop policy if exists rk_org on rk_script_runs;
create policy rk_org on rk_script_runs using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- the owner's disable switch (contract 0108 §6): a disabled script is skipped from the next call on. Turned off from the
-- script's page without a change set (audited); a change set that touches the script's files turns it on again.
create table if not exists rk_script_state (
  org_id      text not null,
  script      text not null,
  disabled_at timestamptz not null default now(),
  disabled_by text not null default '',
  version     text not null default '',
  primary key (org_id, script)
);
alter table rk_script_state enable row level security;
alter table rk_script_state force row level security;
drop policy if exists rk_org on rk_script_state;
create policy rk_org on rk_script_state using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- auto-repeat on a record (contract 0144 §2): a submittable record copied on a calendar cycle by the scheduler, as
-- its owner (a user id, so an e-mail change needs no move). One repeat per record; model-keyed for rename_model and
-- purges. A run row claims one copy in the transaction that makes it.
create table if not exists rk_repeats (
  id          text primary key,              -- rpt_<random>
  org_id      text not null,
  model       text not null,
  record      text not null,
  owner       bigint not null,
  frequency   text not null,                 -- daily | weekly | monthly | quarterly | half_yearly | yearly
  start_on    date not null,
  end_on      date,
  submit      boolean not null default false,
  notify      boolean not null default true,
  enabled     boolean not null default true,
  seq         int not null default 1,
  next_on     date,
  next_at     timestamptz,
  failures    int not null default 0,
  last_run_at timestamptz,
  last_result jsonb not null default '{}',
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
);
create unique index if not exists rk_repeats_record_uq on rk_repeats (org_id, model, record);
create index if not exists rk_repeats_due_idx on rk_repeats (next_at) where enabled;
create index if not exists rk_repeats_owner_idx on rk_repeats (org_id, owner);
create table if not exists rk_repeat_runs (
  org_id  text not null,
  repeat  text not null,
  seq     int not null,
  model   text not null,
  run_on  date not null,
  state   text not null,                     -- made | failed | skipped
  record  text not null default '',
  reason  text not null default '',
  at      timestamptz not null default now(),
  primary key (org_id, repeat, seq)
);
alter table rk_repeats enable row level security;
alter table rk_repeats force row level security;
drop policy if exists rk_org on rk_repeats;
create policy rk_org on rk_repeats using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_repeat_runs enable row level security;
alter table rk_repeat_runs force row level security;
drop policy if exists rk_org on rk_repeat_runs;
create policy rk_org on rk_repeat_runs using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- personal reminders on records (contract 0145 §2): one member's own time and note on a record, fired once by the
-- scheduler (pending -> queued with the job's enqueue, queued -> sent with the notice). member is a user id.
create table if not exists rk_reminders (
  id         text primary key,                -- rem_<random>
  org_id     text not null,
  model      text not null,
  record     text not null,
  member     bigint not null,
  remind_at  timestamptz not null,
  timezone   text not null,
  note       text not null default '',
  whatsapp   boolean not null default false,
  state      text not null default 'pending', -- pending | queued | sent | skipped | cancelled
  reason     text not null default '',
  job        bigint,
  created_at timestamptz not null default now(),
  sent_at    timestamptz,
  seq        bigserial
);
create index if not exists rk_reminders_due_idx on rk_reminders (remind_at) where state = 'pending';
create index if not exists rk_reminders_mine_idx on rk_reminders (org_id, member, state, remind_at);
create index if not exists rk_reminders_record_idx on rk_reminders (org_id, model, record);
alter table rk_reminders enable row level security;
alter table rk_reminders force row level security;
drop policy if exists rk_org on rk_reminders;
create policy rk_org on rk_reminders using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- impersonation for support (contract 0152): an owner, or support under a grant the owner approved, views the app as a
-- member. One row per impersonation, kept as its record (not deleted when it ends). by_* is who is behind it: an owner's
-- account (by_kind owner) or the support person the host named (by_kind support, by_user_id null). session_id is the
-- rk_sessions id that carries it: the owner's own session, or the support session opened with the one-time code
-- (code_hash, code_until; '' once used). No foreign keys to rk_users or rk_sessions (restores load in key order). Org
-- data: RLS like the model tables, carried by backups like rk_sessions.
create table if not exists rk_impersonations (
  id           text primary key,
  org_id       text not null,
  user_id      bigint not null,
  by_kind      text not null,
  by_user_id   bigint,
  by_email     text not null,
  by_name      text not null default '',
  reason       text not null,
  writes       boolean not null default false,
  grant_id     text not null default '',
  session_id   text not null default '',
  code_hash    text not null default '',
  code_until   timestamptz,
  started_at   timestamptz not null,
  expires_at   timestamptz not null,
  ended_at     timestamptz,
  ended_by     text not null default '',
  end_reason   text not null default '',
  write_count  int not null default 0,
  refused      int not null default 0
);
create index if not exists rk_impersonations_org_idx on rk_impersonations (org_id, started_at desc);
create index if not exists rk_impersonations_user_idx on rk_impersonations (org_id, user_id, started_at desc);
create index if not exists rk_impersonations_session_idx on rk_impersonations (session_id) where ended_at is null;
create unique index if not exists rk_impersonations_code_idx on rk_impersonations (code_hash) where code_hash <> '';
alter table rk_impersonations enable row level security;
alter table rk_impersonations force row level security;
drop policy if exists rk_org on rk_impersonations;
create policy rk_org on rk_impersonations using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- the owner's approval for the host's support team (contract 0152 §3): until expires_at (or revoked_at) the host may
-- open support impersonations of this org's members; writes lets those sessions ask for writes.
create table if not exists rk_support_grants (
  id          text primary key,
  org_id      text not null,
  granted_by  text not null,
  note        text not null default '',
  writes      boolean not null default false,
  created_at  timestamptz not null,
  expires_at  timestamptz not null,
  revoked_at  timestamptz,
  revoked_by  text not null default ''
);
create index if not exists rk_support_grants_org_idx on rk_support_grants (org_id, created_at desc);
alter table rk_support_grants enable row level security;
alter table rk_support_grants force row level security;
drop policy if exists rk_org on rk_support_grants;
create policy rk_org on rk_support_grants using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- the impersonation a session acts under (contract 0152 §2): '' for a person's own session
alter table rk_sessions add column if not exists impersonation_id text not null default '';
-- who was behind a version written while impersonating (contract 0152 §5): '' otherwise
alter table rk_record_versions add column if not exists impersonator text not null default '';
-- background report runs (contract 0154): one report or pivot computed by a report_run job as the person who started
-- it, kept 24 hours. result is gzip (a query report's rows as JSON lines, a pivot's answer as JSON). Only created_by
-- reads it, and only while their scope fingerprint is still scope. RLS like the model tables; in no backup; the hourly
-- report_run_purge deletes rows past expires_at.
create table if not exists rk_report_runs (
  id          text primary key,                -- rrn_<random>
  org_id      text not null,
  source      text not null,                   -- report | pivot
  name        text not null,                   -- the report, or the pivot's model
  input       jsonb not null default '{}',
  cache_key   text not null,
  scope       text not null,
  state       text not null default 'queued',  -- queued | running | ready | failed
  error       jsonb,
  meta        jsonb not null default '{}',
  row_count   bigint not null default 0,
  truncated   boolean not null default false,
  result      bytea,
  size        bigint not null default 0,
  created_by  text not null,
  job_id      bigint,
  created_at  timestamptz not null default now(),
  started_at  timestamptz,
  finished_at timestamptz,
  expires_at  timestamptz not null
);
create index if not exists rk_report_runs_mine_idx on rk_report_runs (org_id, created_by, created_at desc);
create index if not exists rk_report_runs_key_idx on rk_report_runs (org_id, created_by, cache_key, created_at desc) where state <> 'failed';
create index if not exists rk_report_runs_open_idx on rk_report_runs (org_id, created_by) where state in ('queued', 'running');
create index if not exists rk_report_runs_expires_idx on rk_report_runs (expires_at);
alter table rk_report_runs enable row level security;
alter table rk_report_runs force row level security;
drop policy if exists rk_org on rk_report_runs;
create policy rk_org on rk_report_runs using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- request profiler (contract 0155): an owner's time-boxed recording of the organisation's requests, with the SQL
-- statements each ran (redacted: never a value). At most one running per org (the partial unique index; one whose
-- time ran out is closed before the next starts). Requests per recording are capped by rk_profiles.requests. No foreign
-- key, so an org archive restores in any table order; recordings are purged 7 days after they ended and beyond the
-- org's newest 10.
create table if not exists rk_profiles (
  id          bigserial primary key,
  org_id      text not null,
  started_by  text not null,
  started_at  timestamptz not null,
  ends_at     timestamptz not null,
  stopped_at  timestamptz,
  stopped_by  text not null default '',
  stop_reason text not null default '',  -- stopped, expired
  requests    int not null default 0,
  dropped     int not null default 0
);
create unique index if not exists rk_profiles_running_idx on rk_profiles (org_id) where stopped_at is null;
create index if not exists rk_profiles_org_idx on rk_profiles (org_id, started_at desc);
create table if not exists rk_profile_requests (
  id          bigserial primary key,
  org_id      text not null,
  profile_id  bigint not null,
  at          timestamptz not null,
  request_id  text not null default '',
  actor       text not null default '',
  method      text not null,
  route       text not null,
  status      int not null,
  duration_us bigint not null,
  sql_count   int not null default 0,
  sql_us      bigint not null default 0,
  statements  jsonb not null default '[]',  -- [{seq, sql, ms, rows, params, error?}], at most 200
  trimmed     int not null default 0
);
create index if not exists rk_profile_requests_profile_idx on rk_profile_requests (profile_id, duration_us desc);
alter table rk_profiles enable row level security;
alter table rk_profiles force row level security;
drop policy if exists rk_org on rk_profiles;
create policy rk_org on rk_profiles using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
alter table rk_profile_requests enable row level security;
alter table rk_profile_requests force row level security;
drop policy if exists rk_org on rk_profile_requests;
create policy rk_org on rk_profile_requests using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
-- base currency and exchange rates (contract 0159). rk_org_currency records the base currency an org's amounts are
-- kept in, the first time the kernel syncs the org; a later config that names another one is refused (currency fields
-- and money twins hold whole minor units of it, so a change would read rupiah as cents). rk_fx_rates holds one rate
-- per org, foreign currency and day: units of the base currency per one unit of the foreign one, entered by hand or
-- written by a flow's fx_rate step (source flow:<name>). A document in a foreign currency whose rate field is empty
-- takes the newest rate on or before its date.
create table if not exists rk_org_currency (
  org_id  text primary key,
  code    text not null,
  set_at  timestamptz not null default now()
);
alter table rk_org_currency enable row level security;
alter table rk_org_currency force row level security;
drop policy if exists rk_org on rk_org_currency;
create policy rk_org on rk_org_currency using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
create table if not exists rk_fx_rates (
  org_id     text not null,
  currency   text not null,                 -- ISO code of the foreign currency
  base       text not null,                 -- the org's base currency when the rate was set
  rate_date  date not null,
  rate       numeric(24,10) not null check (rate > 0),
  source     text not null default 'manual', -- manual | flow:<name>
  set_by     text not null default '',
  updated_at timestamptz not null default now(),
  primary key (org_id, currency, rate_date)
);
alter table rk_fx_rates enable row level security;
alter table rk_fx_rates force row level security;
drop policy if exists rk_org on rk_fx_rates;
create policy rk_org on rk_fx_rates using (rk_org_ok(org_id)) with check (rk_org_ok(org_id));
