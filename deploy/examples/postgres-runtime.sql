-- Run as the migration owner in a dedicated PostgreSQL database after
-- gantry migrate. Use a new role with no ownership, inherited rights or DDL.
-- Replace gantry_runtime with your role if needed. This file adds grants only.
GRANT USAGE ON SCHEMA public TO gantry_runtime;
GRANT SELECT ON public.gantry_schema TO gantry_runtime;
GRANT SELECT, INSERT ON
  public.gantry_audit, public.gantry_pushes
  TO gantry_runtime;
GRANT SELECT, INSERT, UPDATE ON
  public.gantry_config, public.gantry_clusters, public.gantry_agents,
  public.gantry_heads, public.gantry_jobs, public.gantry_authority,
  public.gantry_enrollments, public.gantry_delivery, public.gantry_service_queues
  TO gantry_runtime;
GRANT SELECT, INSERT, DELETE ON
  public.gantry_installed, public.gantry_pending,
  public.gantry_sessions, public.gantry_logins
  TO gantry_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON public.gantry_plans TO gantry_runtime;
