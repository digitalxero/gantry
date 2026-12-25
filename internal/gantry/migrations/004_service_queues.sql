CREATE TABLE IF NOT EXISTS gantry_service_queues (
  cluster_id varchar(63) NOT NULL,
  app varchar(63) NOT NULL,
  head_seq bigint NOT NULL,
  tail_seq bigint NOT NULL,
  generation bigint NOT NULL,
  PRIMARY KEY (cluster_id, app)
);
