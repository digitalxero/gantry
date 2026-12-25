CREATE TABLE IF NOT EXISTS gantry_authority (
  id varchar(32) PRIMARY KEY,
  generation bigint NOT NULL,
  sealed varchar NOT NULL
);
CREATE TABLE IF NOT EXISTS gantry_enrollments (
  cluster_id varchar(63) PRIMARY KEY,
  enrollment_id varchar(64) NOT NULL,
  issued_at bigint NOT NULL,
  expires bigint NOT NULL
);
