-- This fixture writes synthetic history only. Run against an isolated QA database.
BEGIN;

SELECT e.id AS environment_id, e.version AS environment_version, p.owner
FROM environments e JOIN records p ON p.id = e.project_id AND p.kind = 'projects'
WHERE p.id = :'project_id' AND json_extract(p.body, '$.name') = 'Slowdown demo'
  AND e.production = 1
  AND NOT EXISTS (SELECT 1 FROM environment_deployments d WHERE d.project_id = p.id)
\gset

WITH runs (seq, revision, build_ms, state) AS (
    VALUES (1, 'c14a813', 6800, 'superseded'),
           (2, '045f45c', 7500, 'superseded'),
           (3, 'c337c41', 8200, 'superseded'),
           (4, 'f184e23', 27500, 'running')
),
times AS (
    SELECT *, 'slowdown-demo-' || revision AS id, now() - (5 - seq) * interval '3 minutes' AS started,
           E'--- Source preparation ---\nFetched main (bundled demo project)\n\n' AS source_log,
           E'--- Build & test ---\nInstalling locked dependencies\nBundling the dashboard\n' ||
           CASE WHEN seq = 4 THEN E'Bundler took longer than expected\n' ELSE '' END ||
           E'Build complete\nSmoke tests passed\n\n' AS build_log,
           E'--- Startup & readiness ---\nStarting application\nReadiness check passed\n' AS startup_log
    FROM runs
),
history AS (
    SELECT *, started + (build_ms + 2500) * interval '1 ms' AS finished FROM times
),
intents AS (
    INSERT INTO environment_deployments
        (id, environment_id, project_id, state, snapshot, target_config_version, actor,
         trigger, created_at, finished_at, generation)
    SELECT id, :'environment_id', :'project_id', state, '{"strategy":"standard","source_ref":"main"}',
           :'environment_version'::bigint, 'fixture', 'manual',
           floor(extract(epoch FROM started)), floor(extract(epoch FROM finished)), seq
    FROM history
)
INSERT INTO records (id, kind, owner, parent, body)
SELECT id, 'releases', :'owner', :'project_id',
       json_build_object(
           'id', id, 'project_id', :'project_id', 'environment_id', :'environment_id',
           'status', state, 'branch', 'main', 'commit', revision, 'created', started, 'finished', finished,
           'log', source_log || build_log || startup_log,
           'container_releases', json_build_array('fixture-' || revision),
           'deployment_timing_profile', 'terminalo-demo',
           'deployment_timings', json_build_array(
               json_build_object('stage', 'Source preparation', 'duration_ms', 500, 'log_offset', 0),
               json_build_object('stage', 'Build & test', 'duration_ms', build_ms, 'log_offset', octet_length(source_log)),
               json_build_object('stage', 'Startup & readiness', 'duration_ms', 2000, 'log_offset', octet_length(source_log || build_log))
           )
       )::text
FROM history;

INSERT INTO active_environment_deployments (environment_id, deployment_id)
VALUES (:'environment_id', 'slowdown-demo-f184e23');

COMMIT;
