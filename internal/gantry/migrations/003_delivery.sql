CREATE TABLE IF NOT EXISTS gantry_delivery (
  release_id varchar(64) NOT NULL,
  cluster_id varchar(63) NOT NULL,
  seq bigint NOT NULL,
  first_claim bigint NOT NULL,
  updated bigint NOT NULL,
  progress varchar NOT NULL,
  PRIMARY KEY (release_id, cluster_id)
);
