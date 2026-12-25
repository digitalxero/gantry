CREATE TABLE IF NOT EXISTS gantry_config (
  id varchar(32) PRIMARY KEY,
  revision bigint NOT NULL,
  fingerprint varchar(64) NOT NULL,
  epoch bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_clusters (
  id varchar(63) PRIMARY KEY,
  edits varchar NOT NULL,
  label_version bigint NOT NULL,
  generation bigint NOT NULL,
  queued bigint NOT NULL,
  completed bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_agents (
  id varchar(63) PRIMARY KEY,
  agent_version varchar(128) NOT NULL,
  candidates varchar NOT NULL,
  seen_at bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_plans (
  id varchar(64) PRIMARY KEY,
  actor varchar(512) NOT NULL,
  body varchar NOT NULL,
  expires bigint NOT NULL,
  approved_at bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_pushes (
  app varchar(63) NOT NULL,
  revision varchar(64) NOT NULL,
  release_id varchar(64) NOT NULL,
  targets varchar NOT NULL,
  PRIMARY KEY (app, revision)
);
CREATE TABLE IF NOT EXISTS gantry_heads (
  app varchar(63) PRIMARY KEY,
  revision varchar(64) NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_jobs (
  cluster_id varchar(63) NOT NULL,
  seq bigint NOT NULL,
  release_id varchar(64) NOT NULL,
  kind varchar(16) NOT NULL,
  app varchar(63) NOT NULL,
  revision varchar(128) NOT NULL,
  payload varchar NOT NULL,
  status varchar(16) NOT NULL,
  attempts bigint NOT NULL,
  lease varchar(64) NOT NULL,
  expires bigint NOT NULL,
  result_body varchar NOT NULL,
  created bigint NOT NULL,
  finished bigint NOT NULL,
  PRIMARY KEY (cluster_id, seq)
);
CREATE TABLE IF NOT EXISTS gantry_installed (
  cluster_id varchar(63) NOT NULL,
  app varchar(63) NOT NULL,
  manifest varchar NOT NULL,
  PRIMARY KEY (cluster_id, app)
);
CREATE TABLE IF NOT EXISTS gantry_pending (
  cluster_id varchar(63) NOT NULL,
  app varchar(63) NOT NULL,
  seq bigint NOT NULL,
  objects varchar NOT NULL,
  PRIMARY KEY (cluster_id, app)
);
CREATE TABLE IF NOT EXISTS gantry_audit (
  cluster_id varchar(63) NOT NULL,
  event_id varchar(96) NOT NULL,
  created bigint NOT NULL,
  actor varchar(512) NOT NULL,
  action_name varchar(48) NOT NULL,
  app varchar(63) NOT NULL,
  release_id varchar(64) NOT NULL,
  details varchar NOT NULL,
  PRIMARY KEY (cluster_id, event_id)
);
CREATE TABLE IF NOT EXISTS gantry_sessions (
  id varchar(64) PRIMARY KEY,
  actor varchar(512) NOT NULL,
  teams varchar NOT NULL,
  config_hash varchar(64) NOT NULL,
  expires bigint NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_logins (
  id varchar(64) PRIMARY KEY,
  nonce varchar(64) NOT NULL,
  verifier varchar(128) NOT NULL,
  config_hash varchar(64) NOT NULL,
  expires bigint NOT NULL
);
