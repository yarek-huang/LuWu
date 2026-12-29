-- 0011 lifecycle closure: soft archive columns for repositories and materials,
-- and pre-archive state preservation for tasks and bindings (v0.2.4).
--
-- Every change here is additive. The append-only and no-delete triggers of
-- 0002, 0004 and 0010 stay exactly as they were, and no table is rebuilt, so a
-- row that could never be deleted before still cannot be deleted now.
--
-- A soft archived row keeps its identity and its history. Because the old unique
-- keys (project_id, logical_key), (project_id, name) and (node_id, path_key)
-- remain in force, archiving moves the live key value aside into the matching
-- `archived_*` column and gives the live column a suffixed placeholder. Restoring
-- puts the original value back only when nothing else took it in the meantime.

ALTER TABLE repositories ADD COLUMN archived_at INTEGER;
ALTER TABLE repositories ADD COLUMN archived_logical_key TEXT;

ALTER TABLE materials ADD COLUMN archived_at INTEGER;
ALTER TABLE materials ADD COLUMN archived_name TEXT;

ALTER TABLE bots ADD COLUMN archived_name TEXT;

ALTER TABLE bindings ADD COLUMN archived_path_key TEXT;

ALTER TABLE tasks ADD COLUMN pre_archive_state TEXT;
