CREATE INDEX IF NOT EXISTS gantry_installed_by_app ON gantry_installed (app, cluster_id);
CREATE INDEX IF NOT EXISTS gantry_queues_by_app ON gantry_service_queues (app, cluster_id);
CREATE INDEX IF NOT EXISTS gantry_queued_by_sequence ON gantry_jobs (cluster_id, seq) WHERE status='queued';
CREATE INDEX IF NOT EXISTS gantry_leases_by_expiry ON gantry_jobs (cluster_id, expires, seq) WHERE status='running';
CREATE INDEX IF NOT EXISTS gantry_installed_objects ON gantry_installed USING gin ((manifest::jsonb -> 'objects')) WITH (fastupdate = off);
CREATE INDEX IF NOT EXISTS gantry_pending_objects ON gantry_pending USING gin ((objects::jsonb)) WITH (fastupdate = off);
