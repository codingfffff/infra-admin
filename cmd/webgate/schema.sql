CREATE TABLE IF NOT EXISTS admin (
  singleton     boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  username      text NOT NULL,
  password_hash text NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
  username      text PRIMARY KEY,
  name          text NOT NULL,
  phone         text NOT NULL,
  organization  text NOT NULL,
  password_hash text NOT NULL,
  vm_ids        text[] NOT NULL DEFAULT '{}',
  workspaces    text[] NOT NULL DEFAULT '{}'
);

ALTER TABLE users ADD COLUMN IF NOT EXISTS memberships jsonb NOT NULL DEFAULT '[]';
ALTER TABLE users ADD COLUMN IF NOT EXISTS is_admin boolean NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN IF NOT EXISTS disabled boolean NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN IF NOT EXISTS must_change boolean NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN IF NOT EXISTS last_login timestamptz;

-- Workspace grants became project memberships.
UPDATE users SET workspaces = '{}', memberships = memberships ||
  (SELECT jsonb_agg(jsonb_build_object('project', name, 'role', 'member')) FROM unnest(workspaces) AS name)
WHERE workspaces <> '{}';

-- A project also exists without a row here when a VM names it.
CREATE TABLE IF NOT EXISTS projects (
  name        text PRIMARY KEY,
  description text NOT NULL,
  accepting   boolean NOT NULL
);

CREATE TABLE IF NOT EXISTS join_requests (
  id         text PRIMARY KEY,
  username   text NOT NULL,
  project    text NOT NULL,
  reason     text NOT NULL,
  days       integer NOT NULL,
  status     text NOT NULL,
  created    timestamptz NOT NULL,
  decided_by text NOT NULL,
  decided_at timestamptz
);

-- An empty project shows the link to everyone.
CREATE TABLE IF NOT EXISTS shortcuts (
  id          text PRIMARY KEY,
  project     text NOT NULL,
  name        text NOT NULL,
  url         text NOT NULL,
  description text NOT NULL
);

-- One-line commands for the terminal. A personal one (mine) is only for username, an empty project covers everyone.
CREATE TABLE IF NOT EXISTS commands (
  id       text PRIMARY KEY,
  mine     boolean NOT NULL,
  username text NOT NULL,
  project  text NOT NULL,
  name     text NOT NULL,
  command  text NOT NULL
);

-- scope is 'shared' for the VM list and 'personal' for per-user SSH credentials.
CREATE TABLE IF NOT EXISTS vms (
  id                 text PRIMARY KEY,
  scope              text NOT NULL,
  position           bigint GENERATED ALWAYS AS IDENTITY,
  alias              text NOT NULL,
  address            text NOT NULL,
  port               integer NOT NULL,
  username           text NOT NULL,
  group_name         text NOT NULL,
  workspace          text NOT NULL,
  owner              text NOT NULL,
  notes              text NOT NULL,
  vpn_address        text NOT NULL,
  hosts_ip           text NOT NULL,
  skip_hosts         boolean NOT NULL,
  tags               text[] NOT NULL,
  host_key           text NOT NULL,
  encrypted_password bytea NOT NULL,
  UNIQUE (scope, alias)
);

ALTER TABLE vms ADD COLUMN IF NOT EXISTS auth text NOT NULL DEFAULT '';
ALTER TABLE vms ADD COLUMN IF NOT EXISTS env text NOT NULL DEFAULT '';
ALTER TABLE vms ADD COLUMN IF NOT EXISTS jump text NOT NULL DEFAULT '';

-- Favourites and last connections. The administrator created at setup has an empty username.
CREATE TABLE IF NOT EXISTS server_uses (
  username  text NOT NULL,
  vm_id     text NOT NULL REFERENCES vms (id) ON DELETE CASCADE,
  favorite  boolean NOT NULL DEFAULT false,
  connected timestamptz,
  PRIMARY KEY (username, vm_id)
);
CREATE INDEX IF NOT EXISTS server_uses_vm ON server_uses (vm_id);

-- Groups of earlier versions, here and in vms.group_name. The api service turns them into projects.
CREATE TABLE IF NOT EXISTS vm_groups (
  scope    text NOT NULL,
  name     text NOT NULL,
  position integer NOT NULL,
  PRIMARY KEY (scope, name)
);

-- A row without an address hides the default entry of that VM.
CREATE TABLE IF NOT EXISTS hosts_overrides (
  alias      text PRIMARY KEY,
  group_name text,
  ip         text
);

-- seen is refreshed by the gateway that owns an open connection.
CREATE TABLE IF NOT EXISTS connections (
  id       text PRIMARY KEY,
  vm_id    text NOT NULL,
  vm       text NOT NULL,
  username text NOT NULL,
  channel  text NOT NULL,
  status   text NOT NULL,
  started  timestamptz NOT NULL DEFAULT now(),
  ended    timestamptz,
  seen     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS connections_started ON connections (started DESC);

-- url is encrypted, because chat services put the permission to post in it. An empty project covers every VM.
CREATE TABLE IF NOT EXISTS alert_channels (
  id         text PRIMARY KEY,
  project    text NOT NULL,
  name       text NOT NULL,
  url        bytea NOT NULL,
  last_sent  timestamptz,
  last_error text NOT NULL
);

-- A run of failed connection checks. It counts as an incident once failures reaches the limit in alerts.go.
CREATE TABLE IF NOT EXISTS incidents (
  id       text PRIMARY KEY,
  vm_id    text NOT NULL,
  vm       text NOT NULL,
  status   text NOT NULL,
  failures integer NOT NULL,
  started  timestamptz NOT NULL,
  ended    timestamptz
);

CREATE TABLE IF NOT EXISTS audit (
  id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  at     timestamptz NOT NULL,
  actor  text NOT NULL,
  action text NOT NULL,
  target text NOT NULL
);
